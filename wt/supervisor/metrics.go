// Lightweight Prometheus metrics for the supervisor.

package main

import (
	"fmt"
	"net/http"
	"sort"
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
		labels := fmt.Sprintf(`app="%s"`, prometheusLabel(a.name))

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

// renderInflight writes the current in-flight gauge; the caller holds m.mu.
func (m *metrics) renderInflight(builder *strings.Builder) {
	builder.WriteString("# HELP wt_inflight_requests Requests currently being proxied.\n# TYPE wt_inflight_requests gauge\n")

	inflightKeys := make([]string, 0, len(m.inflight))

	for app := range m.inflight {
		inflightKeys = append(inflightKeys, app)
	}

	sort.Strings(inflightKeys)

	for _, app := range inflightKeys {
		writeMetric(builder, "wt_inflight_requests", fmt.Sprintf(`app="%s"`, prometheusLabel(app)), strconv.FormatInt(m.inflight[app], 10))
	}
}

// renderRequests writes request counters; the caller holds m.mu.
//
//nolint:dupl // Request and storage renderers use different key types.
func (m *metrics) renderRequests(builder *strings.Builder) {
	builder.WriteString("# HELP wt_requests_total Proxied requests by app, method and status.\n# TYPE wt_requests_total counter\n")

	requestKeys := make([]requestMetricKey, 0, len(m.requests))

	for key := range m.requests {
		requestKeys = append(requestKeys, key)
	}

	sort.Slice(requestKeys, func(i, j int) bool {
		if requestKeys[i].app != requestKeys[j].app {
			return requestKeys[i].app < requestKeys[j].app
		}

		if requestKeys[i].method != requestKeys[j].method {
			return requestKeys[i].method < requestKeys[j].method
		}

		return requestKeys[i].status < requestKeys[j].status
	})

	for _, key := range requestKeys {
		writeMetric(builder, "wt_requests_total", fmt.Sprintf(`app="%s",method="%s",status="%s"`, prometheusLabel(key.app), prometheusLabel(key.method), prometheusLabel(key.status)), strconv.FormatUint(m.requests[key], 10))
	}
}

// renderStorage writes storage operation counters; the caller holds m.mu.
//
//nolint:dupl // Request and storage renderers use different key types.
func (m *metrics) renderStorage(builder *strings.Builder) {
	builder.WriteString("# HELP wt_storage_operations_total Storage operations by app, pool and result.\n# TYPE wt_storage_operations_total counter\n")

	storageKeys := make([]storageMetricKey, 0, len(m.storage))

	for key := range m.storage {
		storageKeys = append(storageKeys, key)
	}

	sort.Slice(storageKeys, func(i, j int) bool {
		if storageKeys[i].app != storageKeys[j].app {
			return storageKeys[i].app < storageKeys[j].app
		}

		if storageKeys[i].pool != storageKeys[j].pool {
			return storageKeys[i].pool < storageKeys[j].pool
		}

		return storageKeys[i].result < storageKeys[j].result
	})

	for _, key := range storageKeys {
		writeMetric(builder, "wt_storage_operations_total", fmt.Sprintf(`app="%s",pool="%s",result="%s"`, prometheusLabel(key.app), prometheusLabel(key.pool), prometheusLabel(key.result)), strconv.FormatUint(m.storage[key], 10))
	}
}

// writeDurationSummary writes one summary family with its series sorted by less; the caller holds m.mu.
func writeDurationSummary[K comparable](builder *strings.Builder, name, help string, stats map[K]durationStat, less func(a, b K) bool, labels func(key K) string) {
	fmt.Fprintf(builder, "# HELP %s %s\n# TYPE %s summary\n", name, help, name)

	keys := make([]K, 0, len(stats))

	for key := range stats {
		keys = append(keys, key)
	}

	sort.Slice(keys, func(i, j int) bool {
		return less(keys[i], keys[j])
	})

	for _, key := range keys {
		stat := stats[key]
		seriesLabels := labels(key)

		writeMetric(builder, name+"_sum", seriesLabels, fmt.Sprintf("%.6f", float64(stat.nanos)/float64(time.Second)))
		writeMetric(builder, name+"_count", seriesLabels, strconv.FormatUint(stat.count, 10))
	}
}

// renderDurations writes request duration summaries; the caller holds m.mu.
func (m *metrics) renderDurations(builder *strings.Builder) {
	writeDurationSummary(builder, "wt_request_duration_seconds", "Proxied request duration.", m.durations, func(a, b durationMetricKey) bool {
		if a.app != b.app {
			return a.app < b.app
		}

		return a.method < b.method
	}, func(key durationMetricKey) string {
		return fmt.Sprintf(`app="%s",method="%s"`, prometheusLabel(key.app), prometheusLabel(key.method))
	})
}

// renderStorageDurations writes storage duration summaries; the caller holds m.mu.
func (m *metrics) renderStorageDurations(builder *strings.Builder) {
	writeDurationSummary(builder, "wt_storage_operation_duration_seconds", "Storage operation duration.", m.storageDur, func(a, b storageDurationKey) bool {
		if a.app != b.app {
			return a.app < b.app
		}

		return a.pool < b.pool
	}, func(key storageDurationKey) string {
		return fmt.Sprintf(`app="%s",pool="%s"`, prometheusLabel(key.app), prometheusLabel(key.pool))
	})
}

// writeOutcomes writes one counter family from an outcome map.
func writeOutcomes(builder *strings.Builder, name, help string, values map[outcomeKey]uint64) {
	fmt.Fprintf(builder, "# HELP %s %s\n# TYPE %s counter\n", name, help, name)

	keys := make([]outcomeKey, 0, len(values))

	for key := range values {
		keys = append(keys, key)
	}

	sort.Slice(keys, func(i, j int) bool {
		if keys[i].app != keys[j].app {
			return keys[i].app < keys[j].app
		}

		if keys[i].action != keys[j].action {
			return keys[i].action < keys[j].action
		}

		return keys[i].result < keys[j].result
	})

	for _, key := range keys {
		writeMetric(builder, name, fmt.Sprintf(`app="%s",action="%s",result="%s"`, prometheusLabel(key.app), prometheusLabel(key.action), prometheusLabel(key.result)), strconv.FormatUint(values[key], 10))
	}
}

// render writes a Prometheus exposition snapshot. It is intentionally a small hand-written registry so the supervisor keeps one dependency set and no background goroutines.
func (m *metrics) render(s *supervisor) string {
	var builder strings.Builder

	m.mu.Lock()
	m.renderRequests(&builder)
	m.renderDurations(&builder)
	m.renderInflight(&builder)
	m.renderStorage(&builder)
	m.renderStorageDurations(&builder)
	writeOutcomes(&builder, "wt_deploy_total", "Deploy and rollback outcomes.", m.deploys)
	writeOutcomes(&builder, "wt_backup_total", "Backup actions by outcome.", m.backups)
	writeOutcomes(&builder, "wt_jobs_total", "Job outcomes.", m.jobs)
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
