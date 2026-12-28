//go:build integration

// Package integration tests the config sources against emulators. Run it with
// "make integration-test".
package integration

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/Azure/azure-sdk-for-go/sdk/storage/azblob"
	"github.com/aws/aws-sdk-go-v2/aws"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/secretsmanager"
	"github.com/aws/aws-sdk-go-v2/service/ssm"
	ssmtypes "github.com/aws/aws-sdk-go-v2/service/ssm/types"
	clientv3 "go.etcd.io/etcd/client/v3"

	"github.com/PlatformNerds/the-redirector/internal/providers"
)

// address of an emulator; the port can be changed as in docker-compose.yml.
func address(variable, port string) string {
	if p := os.Getenv(variable); p != "" {
		port = p
	}
	return "127.0.0.1:" + port
}

// document returns a config with one rule.
func document(id string) string {
	return fmt.Sprintf(`version: "1.0"
rules:
  - id: %s
    match: {type: exact, path: /old}
    redirect: {to: https://new.example.com/, status: 301}
`, id)
}

type testCase struct {
	kind   string
	config map[string]interface{}
	put    func(ctx context.Context, content string) error // creates or replaces the config
}

func cases(t *testing.T, ctx context.Context, run string) []testCase {
	t.Helper()
	awsURL := "http://" + address("LOCALSTACK_PORT", "4566")
	t.Setenv("AWS_ACCESS_KEY_ID", "test")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "test")
	t.Setenv("AWS_ENDPOINT_URL", awsURL)
	awsCfg, err := awsconfig.LoadDefaultConfig(ctx, awsconfig.WithRegion("us-east-1"))
	if err != nil {
		t.Fatal(err)
	}

	s3Client := s3.NewFromConfig(awsCfg, func(o *s3.Options) { o.UsePathStyle = true })
	if _, err := s3Client.CreateBucket(ctx, &s3.CreateBucketInput{Bucket: &run}); err != nil {
		t.Fatalf("creating S3 bucket: %v", err)
	}
	ssmClient := ssm.NewFromConfig(awsCfg)
	secrets := secretsmanager.NewFromConfig(awsCfg)

	// The account and key are the public defaults of the emulator.
	azure := "DefaultEndpointsProtocol=http;AccountName=devstoreaccount1;" +
		"AccountKey=Eby8vdM02xNOcqFlqUwJPLlmEtlCDXJ1OUzFT50uSRZ6IFsuFq2UVErCz4I6tq/K1SZFPTOtr/KBHBeksoGMGw==;" +
		"BlobEndpoint=http://" + address("AZURITE_PORT", "10000") + "/devstoreaccount1;"
	blobs, err := azblob.NewClientFromConnectionString(azure, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := blobs.CreateContainer(ctx, run, nil); err != nil {
		t.Fatalf("creating Azure container: %v", err)
	}

	gcsURL := "http://" + address("GCS_PORT", "4443")
	if err := send(ctx, http.MethodPost, gcsURL+"/storage/v1/b?project=test", `{"name": "`+run+`"}`); err != nil {
		t.Fatalf("creating GCS bucket: %v", err)
	}

	etcdAddress := address("ETCD_PORT", "2379")
	etcd, err := clientv3.New(clientv3.Config{Endpoints: []string{etcdAddress}, DialTimeout: 5 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { etcd.Close() })

	return []testCase{
		{"s3", map[string]interface{}{"bucket": run, "key": "rules.yaml", "region": "us-east-1", "endpoint": awsURL, "poll_interval": "1s"},
			func(ctx context.Context, content string) error {
				_, err := s3Client.PutObject(ctx, &s3.PutObjectInput{Bucket: &run, Key: aws.String("rules.yaml"), Body: strings.NewReader(content)})
				return err
			}},
		{"parameterstore", map[string]interface{}{"path": "/" + run, "region": "us-east-1", "poll_interval": "1s"},
			func(ctx context.Context, content string) error {
				_, err := ssmClient.PutParameter(ctx, &ssm.PutParameterInput{
					Name: aws.String("/" + run), Value: &content, Type: ssmtypes.ParameterTypeSecureString, Overwrite: aws.Bool(true)})
				return err
			}},
		{"secretsmanager", map[string]interface{}{"secret_id": run, "region": "us-east-1", "poll_interval": "1s"},
			func(ctx context.Context, content string) error {
				if _, err := secrets.CreateSecret(ctx, &secretsmanager.CreateSecretInput{Name: &run, SecretString: &content}); err == nil {
					return nil
				}
				_, err := secrets.PutSecretValue(ctx, &secretsmanager.PutSecretValueInput{SecretId: &run, SecretString: &content})
				return err
			}},
		{"azureblob", map[string]interface{}{"container": run, "blob_name": "rules.yaml", "connection_string": azure, "poll_interval": "1s"},
			func(ctx context.Context, content string) error {
				_, err := blobs.UploadBuffer(ctx, run, "rules.yaml", []byte(content), nil)
				return err
			}},
		{"gcs", map[string]interface{}{"bucket": run, "object": "rules.yaml", "endpoint": gcsURL + "/storage/v1/", "poll_interval": "1s"},
			func(ctx context.Context, content string) error {
				return send(ctx, http.MethodPost, gcsURL+"/upload/storage/v1/b/"+run+"/o?uploadType=media&name=rules.yaml", content)
			}},
		{"consul", map[string]interface{}{"key": run + "/rules", "address": address("CONSUL_PORT", "8500"), "wait_time": "5s"},
			func(ctx context.Context, content string) error {
				return send(ctx, http.MethodPut, "http://"+address("CONSUL_PORT", "8500")+"/v1/kv/"+url.PathEscape(run)+"/rules", content)
			}},
		{"etcd", map[string]interface{}{"key": "/" + run, "endpoints": []interface{}{etcdAddress}},
			func(ctx context.Context, content string) error {
				_, err := etcd.Put(ctx, "/"+run, content)
				return err
			}},
	}
}

func send(ctx context.Context, method, target, body string) error {
	req, err := http.NewRequestWithContext(ctx, method, target, bytes.NewBufferString(body))
	if err != nil {
		return err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		reply, _ := io.ReadAll(resp.Body)
		return fmt.Errorf("HTTP %d: %s", resp.StatusCode, reply)
	}
	return nil
}

// Each source has to deliver the config, and then notice that it changed.
func TestSources(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	run := fmt.Sprintf("redirector-%d", time.Now().UnixNano())

	for _, tt := range cases(t, ctx, run) {
		t.Run(tt.kind, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
			defer cancel()

			source, err := providers.Registry.Create(tt.kind, tt.config)
			if err != nil {
				t.Fatal(err)
			}
			defer source.Close()
			if _, err := source.Fetch(ctx); err == nil {
				t.Error("no error although the config does not exist")
			}

			if err := tt.put(ctx, document("first")); err != nil {
				t.Fatalf("writing config: %v", err)
			}
			if err := source.Validate(ctx); err != nil {
				t.Errorf("Validate: %v", err)
			}
			cfg, err := source.Fetch(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if len(cfg.Rules) != 1 || cfg.Rules[0].ID != "first" {
				t.Fatalf("rules %+v", cfg.Rules)
			}

			updates, err := source.Watch(ctx)
			if err != nil {
				t.Fatal(err)
			}
			time.Sleep(time.Second) // let the watch begin
			if err := tt.put(ctx, document("second")); err != nil {
				t.Fatalf("changing config: %v", err)
			}
			for cfg := range updates { // closed when ctx ends
				if len(cfg.Rules) == 1 && cfg.Rules[0].ID == "second" {
					return
				}
			}
			t.Error("the change was not noticed")
		})
	}
}
