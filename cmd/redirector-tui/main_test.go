package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

// A visitor chooses the path that the TUI shows.
func TestTerminalEscapesAreRemoved(t *testing.T) {
	const attack = `\u001b]52;c;ZXZpbA==\u0007\u001b[2J\u009b31m\u202eevil`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-API-Key") != "key" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if r.URL.Path == "/stats" {
			_, _ = w.Write([]byte(`{"total_requests": 9007199254740993}`))
			return
		}
		_, _ = w.Write([]byte(`[{"path": "/` + attack + `", "rule_id": "` + attack + `", "destination": "` + attack + `", "status": 301}]`))
	}))
	defer srv.Close()

	msg, ok := fetchData(endpoint{srv.URL, "X-API-Key", "key"})().(dataMsg)
	if !ok {
		t.Fatal("no data")
	}
	if msg.summary.TotalRequests != 9007199254740993 || msg.requests[0].Status != 301 {
		t.Errorf("data damaged: %+v", msg)
	}
	m := initialModel(endpoint{}, endpoint{})
	m.requests = msg.requests
	m.updateTable()
	for _, row := range m.table.Rows() {
		for _, cell := range row {
			if strings.ContainsAny(cell, "\x1b\x07\u009b\u202e") {
				t.Errorf("control characters in %q", cell)
			}
		}
	}

	if err, ok := fetchData(endpoint{url: srv.URL})().(errMsg); !ok || !strings.Contains(err.Error(), "401") {
		t.Errorf("missing key: %v", err)
	}
}

func TestTruncateKeepsValidText(t *testing.T) {
	if got := truncate(strings.Repeat("é", 40), 30); !utf8.ValidString(got) || utf8.RuneCountInString(got) != 30 {
		t.Errorf("truncate = %q", got)
	}
}

func TestSortReverse(t *testing.T) {
	m := initialModel(endpoint{}, endpoint{})
	now := time.Now()
	m.requests = []RequestRecord{{Path: "b", Timestamp: now}, {Path: "a", Timestamp: now}, {Path: "b", Timestamp: now}}
	m.setSortField(SortByPath)
	m.setSortField(SortByPath)
	if rows := m.table.Rows(); rows[0][3] != "b" || rows[2][3] != "a" {
		t.Errorf("rows %v", rows)
	}
}
