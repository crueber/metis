package metrics

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

func TestMetricsRegistryAndExport(t *testing.T) {
	r := NewRegistry()

	r.IncCounterWithLabels("metis_http_requests_total", Labels{"route": "/healthz", "method": "GET", "status": "200"})
	r.SetGauge("metis_ws_connections", 42)
	r.SetGaugeWithLabels("metis_build_info", Labels{"version": "0.1.0", "commit": "abc123"}, 1)
	r.ObserveHistogram("metis_http_request_duration_seconds", 0.05)

	var buf bytes.Buffer
	if err := r.WritePrometheus(&buf); err != nil {
		t.Fatalf("unexpected error writing prometheus metrics: %v", err)
	}

	output := buf.String()
	expected := []string{
		`metis_http_requests_total{method="GET",route="/healthz",status="200"} 1`,
		`metis_ws_connections 42`,
		`metis_build_info{commit="abc123",version="0.1.0"} 1`,
		`metis_http_request_duration_seconds_bucket{le="0.025"} 0`,
		`metis_http_request_duration_seconds_bucket{le="0.05"} 1`,
		`metis_http_request_duration_seconds_bucket{le="0.1"} 1`,
		`metis_http_request_duration_seconds_bucket{le="+Inf"} 1`,
		`metis_http_request_duration_seconds_sum 0.05`,
		`metis_http_request_duration_seconds_count 1`,
		`metis_sqlite_busy_total`,
		`metis_edit_batches_total`,
		`metis_edit_ops_total`,
		`metis_lease_active`,
		`metis_lease_acquire_total`,
		`metis_ws_frames_dropped_total`,
		`metis_fts_query_duration_seconds`,
		`metis_job_failures_total`,
		`metis_backup_last_success_timestamp_seconds`,
		`metis_wal_size_bytes`,
	}
	for _, want := range expected {
		if !strings.Contains(output, want) {
			t.Errorf("expected %q in output, got:\n%s", want, output)
		}
	}
}

func TestMetricsConcurrentAccessAndHTTPHandler(t *testing.T) {
	r := NewRegistry()
	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 50; j++ {
				r.IncCounter("metis_sqlite_busy_total")
				r.IncCounterWithLabels("metis_job_failures_total", Labels{"kind": "send_email"})
				r.ObserveHistogram("metis_fts_query_duration_seconds", 0.004)
			}
		}()
	}
	wg.Wait()

	req := httptest.NewRequest(http.MethodGet, "/metrics", nil)
	rec := httptest.NewRecorder()
	r.Handler().ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rec.Code)
	}
	body := rec.Body.String()
	if !strings.Contains(body, "metis_sqlite_busy_total 800") {
		t.Errorf("expected metis_sqlite_busy_total 800, got:\n%s", body)
	}
	if !strings.Contains(body, `metis_job_failures_total{kind="send_email"} 800`) {
		t.Errorf("expected labeled job failures 800, got:\n%s", body)
	}
	if !strings.Contains(body, `metis_fts_query_duration_seconds_count 800`) {
		t.Errorf("expected histogram count 800, got:\n%s", body)
	}
}

func TestMetricsAdditionalBranches(t *testing.T) {
	r := NewRegistry()
	r.AddCounter("metis_edit_ops_total", 5)
	r.AddCounter("unknown_counter", 1)
	r.AddGauge("metis_lease_active", 3)
	r.AddGaugeWithLabels("metis_lease_active", Labels{"scope": "page"}, 2)
	r.SetGauge("unknown_gauge", 1)
	r.ObserveHistogramWithLabels("metis_http_request_duration_seconds", Labels{"route": "/healthz", "method": "GET"}, 0.02)
	r.ObserveHistogram("unknown_hist", 1.0)

	var buf bytes.Buffer
	if err := r.WritePrometheus(&buf); err != nil {
		t.Fatalf("WritePrometheus: %v", err)
	}
	out := buf.String()
	for _, want := range []string{
		`metis_edit_ops_total 5`,
		`metis_lease_active 3`,
		`metis_lease_active{scope="page"} 2`,
		`metis_http_request_duration_seconds_count{method="GET",route="/healthz"} 1`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in metrics output:\n%s", want, out)
		}
	}
}
