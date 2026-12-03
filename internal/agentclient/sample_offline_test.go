package agentclient

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/laevitas/cli/internal/config"
)

func TestOfflineSampleDeterministicAndFallback(t *testing.T) {
	sample := OfflineSample()
	if sample["synthetic"] != true {
		t.Fatalf("expected synthetic=true, got %v", sample["synthetic"])
	}
	if sample["source"] != "offline-sample" {
		t.Fatalf("expected source=offline-sample, got %v", sample["source"])
	}

	// Closed server simulates offline environment — SampleWithFallback should
	// return deterministic offline sample cleanly.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	closedURL := srv.URL
	srv.Close()

	t.Setenv("LAEVITAS_CONFIG_DIR", t.TempDir())
	c, err := New(&config.Config{BaseURL: closedURL})
	if err != nil {
		t.Fatalf("New failed: %v", err)
	}

	gotOffline, err := c.SampleWithFallback(context.Background(), true)
	if err != nil || gotOffline["source"] != "offline-sample" {
		t.Fatalf("SampleWithFallback(offline=true) = %v, %v", gotOffline, err)
	}

	gotFallback, err := c.SampleWithFallback(context.Background(), false)
	if err != nil || gotFallback["source"] != "offline-sample" {
		t.Fatalf("SampleWithFallback(network down) = %v, %v", gotFallback, err)
	}
}
