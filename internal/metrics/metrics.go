package metrics

import (
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
)

// Labels represents Prometheus metric label key-value pairs.
type Labels map[string]string

type counterFamily struct {
	mu     sync.RWMutex
	help   string
	values map[string]*labeledInt64
}

type gaugeFamily struct {
	mu     sync.RWMutex
	help   string
	values map[string]*labeledInt64
}

type labeledInt64 struct {
	labelStr string
	val      atomic.Int64
}

type Histogram struct {
	mu       sync.Mutex
	labelStr string
	buckets  []float64
	counts   []uint64 // exact count per bucket (value <= buckets[i])
	sum      float64
	count    uint64
}

type histogramFamily struct {
	mu      sync.RWMutex
	help    string
	buckets []float64
	values  map[string]*Histogram
}

// Registry holds all Prometheus metrics for Metis.
type Registry struct {
	mu         sync.RWMutex
	counters   map[string]*counterFamily
	gauges     map[string]*gaugeFamily
	histograms map[string]*histogramFamily
}

var DefaultRegistry = NewRegistry()

func NewRegistry() *Registry {
	r := &Registry{
		counters:   make(map[string]*counterFamily),
		gauges:     make(map[string]*gaugeFamily),
		histograms: make(map[string]*histogramFamily),
	}

	r.RegisterCounter("metis_http_requests_total")
	r.RegisterHistogram("metis_http_request_duration_seconds", []float64{0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10})
	r.RegisterCounter("metis_sqlite_busy_total")
	r.RegisterCounter("metis_edit_batches_total")
	r.RegisterCounter("metis_edit_ops_total")
	r.RegisterGauge("metis_lease_active")
	r.RegisterCounter("metis_lease_acquire_total")
	r.RegisterGauge("metis_ws_connections")
	r.RegisterCounter("metis_ws_frames_dropped_total")
	r.RegisterCounter("metis_auth_login_total")
	r.RegisterCounter("metis_authz_denied_total")
	r.RegisterCounter("metis_upload_rejected_total")
	r.RegisterHistogram("metis_fts_query_duration_seconds", []float64{0.001, 0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1})
	r.RegisterCounter("metis_job_failures_total")
	r.RegisterGauge("metis_backup_last_success_timestamp_seconds")
	r.RegisterGauge("metis_wal_size_bytes")
	r.RegisterGauge("metis_build_info")

	return r
}

func (r *Registry) RegisterCounter(name string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, ok := r.counters[name]; !ok {
		r.counters[name] = &counterFamily{
			values: map[string]*labeledInt64{"": {labelStr: ""}},
		}
	}
}

func (r *Registry) RegisterGauge(name string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, ok := r.gauges[name]; !ok {
		r.gauges[name] = &gaugeFamily{
			values: map[string]*labeledInt64{"": {labelStr: ""}},
		}
	}
}

func (r *Registry) RegisterHistogram(name string, buckets []float64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, ok := r.histograms[name]; !ok {
		sorted := make([]float64, len(buckets))
		copy(sorted, buckets)
		sort.Float64s(sorted)
		r.histograms[name] = &histogramFamily{
			buckets: sorted,
			values: map[string]*Histogram{
				"": {
					labelStr: "",
					buckets:  sorted,
					counts:   make([]uint64, len(sorted)),
				},
			},
		}
	}
}

func (r *Registry) IncCounter(name string) {
	r.AddCounterWithLabels(name, nil, 1)
}

func (r *Registry) IncCounterWithLabels(name string, labels Labels) {
	r.AddCounterWithLabels(name, labels, 1)
}

func (r *Registry) AddCounter(name string, delta int64) {
	r.AddCounterWithLabels(name, nil, delta)
}

func (r *Registry) AddCounterWithLabels(name string, labels Labels, delta int64) {
	r.mu.RLock()
	fam, ok := r.counters[name]
	r.mu.RUnlock()
	if !ok {
		return
	}

	key := formatLabels(labels)
	fam.mu.RLock()
	series, ok := fam.values[key]
	fam.mu.RUnlock()
	if !ok {
		fam.mu.Lock()
		series, ok = fam.values[key]
		if !ok {
			series = &labeledInt64{labelStr: key}
			fam.values[key] = series
		}
		fam.mu.Unlock()
	}
	series.val.Add(delta)
}

func (r *Registry) SetGauge(name string, val int64) {
	r.SetGaugeWithLabels(name, nil, val)
}

func (r *Registry) SetGaugeWithLabels(name string, labels Labels, val int64) {
	series := r.getOrCreateGaugeSeries(name, labels)
	if series != nil {
		series.val.Store(val)
	}
}

func (r *Registry) AddGauge(name string, delta int64) {
	r.AddGaugeWithLabels(name, nil, delta)
}

func (r *Registry) AddGaugeWithLabels(name string, labels Labels, delta int64) {
	series := r.getOrCreateGaugeSeries(name, labels)
	if series != nil {
		series.val.Add(delta)
	}
}

func (r *Registry) getOrCreateGaugeSeries(name string, labels Labels) *labeledInt64 {
	r.mu.RLock()
	fam, ok := r.gauges[name]
	r.mu.RUnlock()
	if !ok {
		return nil
	}

	key := formatLabels(labels)
	fam.mu.RLock()
	series, ok := fam.values[key]
	fam.mu.RUnlock()
	if !ok {
		fam.mu.Lock()
		series, ok = fam.values[key]
		if !ok {
			series = &labeledInt64{labelStr: key}
			fam.values[key] = series
		}
		fam.mu.Unlock()
	}
	return series
}

func (r *Registry) ObserveHistogram(name string, value float64) {
	r.ObserveHistogramWithLabels(name, nil, value)
}

func (r *Registry) ObserveHistogramWithLabels(name string, labels Labels, value float64) {
	r.mu.RLock()
	fam, ok := r.histograms[name]
	r.mu.RUnlock()
	if !ok {
		return
	}

	key := formatLabels(labels)
	fam.mu.RLock()
	h, ok := fam.values[key]
	fam.mu.RUnlock()
	if !ok {
		fam.mu.Lock()
		h, ok = fam.values[key]
		if !ok {
			h = &Histogram{
				labelStr: key,
				buckets:  fam.buckets,
				counts:   make([]uint64, len(fam.buckets)),
			}
			fam.values[key] = h
		}
		fam.mu.Unlock()
	}

	h.mu.Lock()
	defer h.mu.Unlock()
	h.count++
	h.sum += value
	for i, b := range h.buckets {
		if value <= b {
			h.counts[i]++
		}
	}
}

func (r *Registry) WritePrometheus(w io.Writer) error {
	r.mu.RLock()
	defer r.mu.RUnlock()

	counterNames := make([]string, 0, len(r.counters))
	for k := range r.counters {
		counterNames = append(counterNames, k)
	}
	sort.Strings(counterNames)

	gaugeNames := make([]string, 0, len(r.gauges))
	for k := range r.gauges {
		gaugeNames = append(gaugeNames, k)
	}
	sort.Strings(gaugeNames)

	histNames := make([]string, 0, len(r.histograms))
	for k := range r.histograms {
		histNames = append(histNames, k)
	}
	sort.Strings(histNames)

	for _, name := range counterNames {
		fam := r.counters[name]
		if _, err := fmt.Fprintf(w, "# TYPE %s counter\n", name); err != nil {
			return err
		}
		fam.mu.RLock()
		keys := sortedSeriesKeys(fam.values)
		for _, k := range keys {
			s := fam.values[k]
			// Emit unlabeled default series if no labeled series exist or if it was touched/is sole series
			if k == "" && len(keys) > 1 && s.val.Load() == 0 {
				continue
			}
			if _, err := fmt.Fprintf(w, "%s%s %d\n", name, s.labelStr, s.val.Load()); err != nil {
				fam.mu.RUnlock()
				return err
			}
		}
		fam.mu.RUnlock()
	}

	for _, name := range gaugeNames {
		fam := r.gauges[name]
		if _, err := fmt.Fprintf(w, "# TYPE %s gauge\n", name); err != nil {
			return err
		}
		fam.mu.RLock()
		keys := sortedSeriesKeys(fam.values)
		for _, k := range keys {
			s := fam.values[k]
			if k == "" && len(keys) > 1 && s.val.Load() == 0 {
				continue
			}
			if _, err := fmt.Fprintf(w, "%s%s %d\n", name, s.labelStr, s.val.Load()); err != nil {
				fam.mu.RUnlock()
				return err
			}
		}
		fam.mu.RUnlock()
	}

	for _, name := range histNames {
		fam := r.histograms[name]
		if _, err := fmt.Fprintf(w, "# TYPE %s histogram\n", name); err != nil {
			return err
		}
		fam.mu.RLock()
		keys := sortedHistKeys(fam.values)
		for _, k := range keys {
			h := fam.values[k]
			h.mu.Lock()
			if k == "" && len(keys) > 1 && h.count == 0 {
				h.mu.Unlock()
				continue
			}
			for i, b := range h.buckets {
				bucketLabels := appendLabel(h.labelStr, fmt.Sprintf(`le="%g"`, b))
				if _, err := fmt.Fprintf(w, "%s_bucket%s %d\n", name, bucketLabels, h.counts[i]); err != nil {
					h.mu.Unlock()
					fam.mu.RUnlock()
					return err
				}
			}
			infLabels := appendLabel(h.labelStr, `le="+Inf"`)
			if _, err := fmt.Fprintf(w, "%s_bucket%s %d\n", name, infLabels, h.count); err != nil {
				h.mu.Unlock()
				fam.mu.RUnlock()
				return err
			}
			if _, err := fmt.Fprintf(w, "%s_sum%s %g\n%s_count%s %d\n", name, h.labelStr, h.sum, name, h.labelStr, h.count); err != nil {
				h.mu.Unlock()
				fam.mu.RUnlock()
				return err
			}
			h.mu.Unlock()
		}
		fam.mu.RUnlock()
	}

	return nil
}

// Handler returns an http.Handler serving Prometheus text exposition.
func (r *Registry) Handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
		_ = r.WritePrometheus(w)
	})
}

func formatLabels(labels Labels) string {
	if len(labels) == 0 {
		return ""
	}
	keys := make([]string, 0, len(labels))
	for k := range labels {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var sb strings.Builder
	sb.WriteByte('{')
	for i, k := range keys {
		if i > 0 {
			sb.WriteByte(',')
		}
		sb.WriteString(k)
		sb.WriteString(`="`)
		sb.WriteString(escapeLabelValue(labels[k]))
		sb.WriteByte('"')
	}
	sb.WriteByte('}')
	return sb.String()
}

func appendLabel(existing, extra string) string {
	if existing == "" {
		return "{" + extra + "}"
	}
	return existing[:len(existing)-1] + "," + extra + "}"
}

func escapeLabelValue(v string) string {
	v = strings.ReplaceAll(v, `\`, `\\`)
	v = strings.ReplaceAll(v, `"`, `\"`)
	v = strings.ReplaceAll(v, "\n", `\n`)
	return v
}

func sortedSeriesKeys(m map[string]*labeledInt64) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func sortedHistKeys(m map[string]*Histogram) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// Convenience package-level functions using DefaultRegistry.
func IncCounter(name string) { DefaultRegistry.IncCounter(name) }
func IncCounterWithLabels(name string, labels Labels) {
	DefaultRegistry.IncCounterWithLabels(name, labels)
}
func AddCounter(name string, delta int64) { DefaultRegistry.AddCounter(name, delta) }
func AddCounterWithLabels(name string, labels Labels, delta int64) {
	DefaultRegistry.AddCounterWithLabels(name, labels, delta)
}
func SetGauge(name string, val int64) { DefaultRegistry.SetGauge(name, val) }
func SetGaugeWithLabels(name string, labels Labels, val int64) {
	DefaultRegistry.SetGaugeWithLabels(name, labels, val)
}
func AddGauge(name string, delta int64) { DefaultRegistry.AddGauge(name, delta) }
func AddGaugeWithLabels(name string, labels Labels, delta int64) {
	DefaultRegistry.AddGaugeWithLabels(name, labels, delta)
}
func ObserveHistogram(name string, val float64) { DefaultRegistry.ObserveHistogram(name, val) }
func ObserveHistogramWithLabels(name string, labels Labels, val float64) {
	DefaultRegistry.ObserveHistogramWithLabels(name, labels, val)
}
func WritePrometheus(w io.Writer) error { return DefaultRegistry.WritePrometheus(w) }
func Handler() http.Handler             { return DefaultRegistry.Handler() }
