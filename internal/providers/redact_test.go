package providers

import (
	"bytes"
	"context"
	"errors"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"
)

// No error of any source may contain a credential, whether it is returned by
// the constructor, Fetch or Validate, or logged while watching.
func TestErrorsDoNotContainCredentials(t *testing.T) {
	const secret = "TOPSECRET"
	var logged bytes.Buffer
	old := log.Logger
	log.Logger = zerolog.New(zerolog.SyncWriter(&logged))
	defer func() { log.Logger = old }()

	endpoint := "http://user:" + secret + "@127.0.0.1:1"
	for k, v := range map[string]string{
		"AWS_ACCESS_KEY_ID": "x", "AWS_SECRET_ACCESS_KEY": secret, "AWS_REGION": "us-east-1", "AWS_MAX_ATTEMPTS": "1",
		"AWS_ENDPOINT_URL": endpoint + "/?token=" + secret, "AWS_CONFIG_FILE": "/dev/null", "AWS_SHARED_CREDENTIALS_FILE": "/dev/null",
	} {
		t.Setenv(k, v)
	}
	sas := "sv=2024-01-01&sig=" + secret
	for name, cfg := range map[string]map[string]any{
		"http":           {"url": endpoint + "/rules?token=" + secret},
		"http bad url":   {"url": "http://user:" + secret + "@bad host/?token=" + secret},
		"github":         {"repository": "o/r", "token": secret, "base_url": endpoint},
		"github bad url": {"repository": "o/r", "token": secret, "base_url": "http://user:" + secret + "@bad host"},
		"gitlab":         {"project": "o/r", "token": secret, "base_url": endpoint},
		"gitlab bad url": {"project": "o/r", "token": secret, "base_url": "http://user:" + secret + "@bad host"},
		"s3":             {"bucket": "b", "key": "k", "endpoint": endpoint + "/?sig=" + secret},
		"parameterstore": {"path": "/p"},
		"secretsmanager": {"secret_id": "s"},
		"azureblob":      {"container": "c", "blob_name": "b", "connection_string": "BlobEndpoint=http://127.0.0.1:1/a;SharedAccessSignature=" + sas},
		"azureblob bad":  {"container": "c", "blob_name": "b", "connection_string": "BlobEndpoint=http://bad host:x/a;SharedAccessSignature=" + sas},
		"gcs":            {"bucket": "b", "object": "o", "endpoint": endpoint + "/storage/v1/?key=" + secret},
		"consul":         {"key": "k", "address": endpoint, "token": secret},
		"etcd":           {"key": "k", "endpoints": []string{endpoint}, "username": "u", "password": secret, "dial_timeout": "200ms", "request_timeout": "200ms"},
	} {
		t.Run(name, func(t *testing.T) {
			kind, _, _ := strings.Cut(name, " ")
			factory, _ := Registry.Get(kind)
			ctx, cancel := context.WithTimeout(context.Background(), 700*time.Millisecond)
			defer cancel()
			source, err := factory(cfg)
			if err == nil {
				defer source.Close()
				_, err = source.Fetch(ctx)
				err = errors.Join(err, source.Validate(ctx))
				if updates, watchErr := source.Watch(ctx); watchErr == nil && source.SupportsWatch() {
					<-ctx.Done()
					for range updates {
					}
				}
			}
			if err == nil {
				t.Fatal("no error")
			}
			if strings.Contains(err.Error(), secret) {
				t.Errorf("credential in error: %v", err)
			}
		})
	}
	if strings.Contains(logged.String(), secret) {
		t.Errorf("credential in log: %s", logged.String())
	}
}

func TestRedact(t *testing.T) {
	for in, want := range map[string]string{
		`Get "https://a.example/b?sig=S&x=1": refused`:   `Get "https://a.example/b": refused`,
		`parse "https://u:p w/?#@h/x": bad`:              `parse "https://h/x": bad`,
		`dial https://u:p@h:1/x, retry`:                  `dial https://h:1/x, retry`,
		`https://h/users/@me`:                            `https://h/users/@me`,
		`bad AccountName=a;AccountKey=abc==;X=y`:         `bad AccountName=a;AccountKey=REDACTED;X=y`,
		`X-Amz-Signature=abc&X-Amz-Security-Token=def`:   `X-Amz-Signature=REDACTED&X-Amz-Security-Token=REDACTED`,
		`key config/rules.yaml not found, line 3: a "b"`: `key config/rules.yaml not found, line 3: a "b"`,
	} {
		if got := redact(in); got != want {
			t.Errorf("%s\n got %s\nwant %s", in, got, want)
		}
	}
	inner := &url.Error{Op: "Get", URL: "https://a.example/?sig=S", Err: context.DeadlineExceeded}
	if err := clean(inner); !errors.Is(err, context.DeadlineExceeded) || strings.Contains(err.Error(), "sig") {
		t.Errorf("%v", err)
	}
}
