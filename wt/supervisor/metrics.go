// Lightweight Prometheus metrics for the supervisor.

package main

import (
	"fmt"
	"iter"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

type (
	durationMetricKey struct {
		app, method string
	}

	durationStat struct {
		count, nanos uint64
	}

	// metricKey is one series of a labelled family.
	metricKey interface {
		comparable

		labels() string
	}

	outcomeKey struct {
		app, action, result string
	}

	requestMetricKey struct {
		app, method, status string
	}

	storageDurationKey struct {
		app, pool string
	}

	storageMetricKey struct {
		app, pool, result string
	}

	metrics struct {
		mu sync.Mutex
		requests map[requestMetricKey]uint64
		durations map[durationMetricKey]durationStat
		inflight map[string]int64
		storage map[storageMetricKey]uint64
		storageDur map[storageDurationKey]durationStat
		deploys, backups, jobs map[outcomeKey]uint64
	}
)

func (m *metrics) beginRequest(app string) {
	if m == nil {
		return
	}

	m.mu.Lock()

	m.inflight[app]++

	m.mu.Unlock()
}

// metricMethod keeps the method label to a fixed set, because clients can send any token as a method.
func metricMethod(method string) string {
	switch method {
	case http.MethodConnect, http.MethodDelete, http.MethodGet, http.MethodHead, http.MethodOptions, http.MethodPatch, http.MethodPost, http.MethodPut, http.MethodTrace:
		return method
	}

	return "OTHER"
}

func (m *metrics) endRequest(app, method string, status int, duration time.Duration) {
	if m == nil {
		return
	}

	method = metricMethod(method)
	statusText := strconv.Itoa(status)

	m.mu.Lock()

	m.inflight[app]--

	if m.inflight[app] < 0 {
		m.inflight[app] = 0
	}

	m.requests[requestMetricKey{
		app: app,
		method: method,
		status: statusText,
	}]++
	stat := m.durations[durationMetricKey{
		app: app,
		method: method,
	}]
	stat.count++
	stat.nanos += uint64(duration) //nolint:gosec // Durations are non-negative.
	m.durations[durationMetricKey{
		app: app,
		method: method,
	}] = stat

	m.mu.Unlock()
}

func (m *metrics) observeOutcome(target map[outcomeKey]uint64, app, action, result string) {
	if m == nil {
		return
	}

	m.mu.Lock()

	target[outcomeKey{
		app: app,
		action: action,
		result: result,
	}]++

	m.mu.Unlock()
}

func (m *metrics) observeBackup(app, action, result string) {
	if m == nil {
		return
	}

	m.observeOutcome(m.backups, app, action, result)
}

func (m *metrics) observeDeploy(app, result string) {
	if m == nil {
		return
	}

	m.observeOutcome(m.deploys, app, "deploy", result)
}

func (m *metrics) observeJob(app, result string) {
	if m == nil {
		return
	}

	m.observeOutcome(m.jobs, app, "job", result)
}

func (m *metrics) observeStorage(app, pool string, err error, duration time.Duration) {
	if m == nil {
		return
	}

	result := "ok"

	if err != nil {
		result = "error"
	}

	m.mu.Lock()

	m.storage[storageMetricKey{
		app: app,
		pool: pool,
		result: result,
	}]++
	stat := m.storageDur[storageDurationKey{
		app: app,
		pool: pool,
	}]
	stat.count++
	stat.nanos += uint64(duration) //nolint:gosec // Durations are non-negative.
	m.storageDur[storageDurationKey{
		app: app,
		pool: pool,
	}] = stat

	m.mu.Unlock()
}

func newMetrics() *metrics {
	return &metrics{
		requests: map[requestMetricKey]uint64{},
		durations: map[durationMetricKey]durationStat{},
		inflight: map[string]int64{},
		storage: map[storageMetricKey]uint64{},
		storageDur: map[storageDurationKey]durationStat{},
		deploys: map[outcomeKey]uint64{},
		backups: map[outcomeKey]uint64{},
		jobs: map[outcomeKey]uint64{},
	}
}

// prometheusLabel escapes a value for use inside a Prometheus label.
func prometheusLabel(value string) string {
	value = strings.ReplaceAll(value, `\`, `\\`)
	value = strings.ReplaceAll(value, "\n", `\n`)
	value = strings.ReplaceAll(value, `"`, `\"`)

	return value
}

// promLabels renders name and value pairs as Prometheus labels.
func promLabels(pairs ...string) string {
	labels := make([]string, 0, len(pairs)/2)

	for pair := range slices.Chunk(pairs, 2) {
		labels = append(labels, pair[0]+`="`+prometheusLabel(pair[1])+`"`)
	}

	return strings.Join(labels, ",")
}

// writeMetric appends one metric sample with optional labels.
func writeMetric(builder *strings.Builder, name, labels, value string) {
	builder.WriteString(name)

	if labels != "" {
		builder.WriteByte('{')
		builder.WriteString(labels)
		builder.WriteByte('}')
	}

	builder.WriteByte(' ')
	builder.WriteString(value)
	builder.WriteByte('\n')
}

// renderApps writes the per-app gauges outside the metrics lock.
func (m *metrics) renderApps(builder *strings.Builder, s *supervisor) {
	builder.WriteString("# HELP wt_app_cpu_percent CPU usage of one app process.\n# TYPE wt_app_cpu_percent gauge\n")
	builder.WriteString("# HELP wt_app_memory_bytes Proportional set size of one app process, falling back to resident memory.\n# TYPE wt_app_memory_bytes gauge\n")
	builder.WriteString("# HELP wt_app_ready Whether the app is ready for traffic.\n# TYPE wt_app_ready gauge\n")
	builder.WriteString("# HELP wt_app_disk_bytes Measured /data and database bytes.\n# TYPE wt_app_disk_bytes gauge\n")

	for _, a := range s.allApps() {
		cpu, memory, _ := a.resourceStats()
		_, ready := a.servingState()
		labels := promLabels("app", a.name)

		writeMetric(builder, "wt_app_cpu_percent", labels, fmt.Sprintf("%.3f", cpu))
		writeMetric(builder, "wt_app_memory_bytes", labels, strconv.FormatInt(memory, 10))

		var readyValue int

		if ready {
			readyValue = 1
		}

		writeMetric(builder, "wt_app_ready", labels, strconv.Itoa(readyValue))
		writeMetric(builder, "wt_app_disk_bytes", labels, strconv.FormatInt(s.diskBytes(a), 10))
	}
}

func (k durationMetricKey) labels() string {
	return promLabels("app", k.app, "method", k.method)
}

func (k outcomeKey) labels() string {
	return promLabels("app", k.app, "action", k.action, "result", k.result)
}

func (k requestMetricKey) labels() string {
	return promLabels("app", k.app, "method", k.method, "status", k.status)
}

func (k storageDurationKey) labels() string {
	return promLabels("app", k.app, "pool", k.pool)
}

func (k storageMetricKey) labels() string {
	return promLabels("app", k.app, "pool", k.pool, "result", k.result)
}

// sortedSeries yields a family's label sets in order with their values.
func sortedSeries[K metricKey, V any](values map[K]V) iter.Seq2[string, V] {
	return func(yield func(string, V) bool) {
		series := make(map[string]V, len(values))

		for key, value := range values {
			series[key.labels()] = value
		}

		for _, labels := range slices.Sorted(maps.Keys(series)) {
			if !yield(labels, series[labels]) {
				return
			}
		}
	}
}

// writeCounters writes one counter family; the caller holds m.mu.
func writeCounters[K metricKey](builder *strings.Builder, name, help string, values map[K]uint64) {
	fmt.Fprintf(builder, "# HELP %s %s\n# TYPE %s counter\n", name, help, name)

	for labels, value := range sortedSeries(values) {
		writeMetric(builder, name, labels, strconv.FormatUint(value, 10))
	}
}

// writeDurations writes one summary family; the caller holds m.mu.
func writeDurations[K metricKey](builder *strings.Builder, name, help string, values map[K]durationStat) {
	fmt.Fprintf(builder, "# HELP %s %s\n# TYPE %s summary\n", name, help, name)

	for labels, stat := range sortedSeries(values) {
		writeMetric(builder, name+"_sum", labels, fmt.Sprintf("%.6f", float64(stat.nanos)/float64(time.Second)))
		writeMetric(builder, name+"_count", labels, strconv.FormatUint(stat.count, 10))
	}
}

// renderInflight writes the current in-flight gauge; the caller holds m.mu.
func (m *metrics) renderInflight(builder *strings.Builder) {
	builder.WriteString("# HELP wt_inflight_requests Requests currently being proxied.\n# TYPE wt_inflight_requests gauge\n")

	for _, app := range slices.Sorted(maps.Keys(m.inflight)) {
		writeMetric(builder, "wt_inflight_requests", promLabels("app", app), strconv.FormatInt(m.inflight[app], 10))
	}
}

// render writes a Prometheus exposition snapshot. It is intentionally a small hand-written registry so the supervisor keeps one dependency set and no background goroutines.
func (m *metrics) render(s *supervisor) string {
	var builder strings.Builder

	m.mu.Lock()
	writeCounters(&builder, "wt_requests_total", "Proxied requests by app, method and status.", m.requests)
	writeDurations(&builder, "wt_request_duration_seconds", "Proxied request duration.", m.durations)
	m.renderInflight(&builder)
	writeCounters(&builder, "wt_storage_operations_total", "Storage operations by app, pool and result.", m.storage)
	writeDurations(&builder, "wt_storage_operation_duration_seconds", "Storage operation duration.", m.storageDur)
	writeCounters(&builder, "wt_deploy_total", "Deploy and rollback outcomes.", m.deploys)
	writeCounters(&builder, "wt_backup_total", "Backup actions by outcome.", m.backups)
	writeCounters(&builder, "wt_jobs_total", "Job outcomes.", m.jobs)
	m.mu.Unlock()
	m.renderApps(&builder, s)

	return builder.String()
}

func (s *supervisor) handleMetrics(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAdmin(w, r); !ok {
		return
	}

	if s.metrics == nil {
		writeError(w, http.StatusServiceUnavailable, "metrics unavailable")
		return
	}

	w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")

	_, _ = w.Write([]byte(s.metrics.render(s)))
}
