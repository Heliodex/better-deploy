package main

import (
	"context"
	"embed"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net/http"
	"os"
	"sort"
	"strings"
	"sync"
	"time"
)

type (
	// hub fans out app snapshots to SSE subscribers. Snapshots carry full state, so a slow subscriber that misses an update converges on the next one.
	hub struct {
		mu sync.Mutex
		subs map[chan []byte]struct{}
	}

	snapshotMessage struct {
		Type string `json:"type"`
		Apps []appInfo `json:"apps"`
	}
)

// maxBackupRequestBytes caps the small JSON body used to change backup settings.
const maxBackupRequestBytes = 4 << 10

//go:generate sh -c "cd web && bun install --frozen-lockfile && bun run build"

//go:embed all:web/build
var adminFiles embed.FS

// adminStatic serves the embedded admin panel. SvelteKit emits root-relative URLs under the /admin base path, so the mux strips the prefix first.
func adminStatic() http.Handler {
	sub, err := fs.Sub(adminFiles, "web/build")
	if err != nil {
		return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			http.Error(w, "admin panel not built", http.StatusInternalServerError)
		})
	}

	files := http.FileServer(http.FS(sub))

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/_app/immutable/") {
			w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		} else {
			// Entry HTML must revalidate so panels pick up new bundles after a supervisor update.
			w.Header().Set("Cache-Control", "no-cache")
		}

		files.ServeHTTP(w, r)
	})
}

func (h *hub) hasSubscribers() bool {
	h.mu.Lock()

	defer h.mu.Unlock()

	return len(h.subs) > 0
}

// publish fans a snapshot out without blocking a slow subscriber.
func (h *hub) publish(message []byte) {
	h.mu.Lock()

	defer h.mu.Unlock()

	for messages := range h.subs {
		select {
		case messages <- message:
		default:
		}
	}
}

// subscribe registers a buffered channel for snapshot broadcasts.
func (h *hub) subscribe() chan []byte {
	h.mu.Lock()

	defer h.mu.Unlock()

	messages := make(chan []byte, 4)
	h.subs[messages] = struct{}{}

	return messages
}

// unsubscribe removes a channel without closing it, so a concurrent publish cannot panic.
func (h *hub) unsubscribe(messages chan []byte) {
	h.mu.Lock()

	defer h.mu.Unlock()

	delete(h.subs, messages)
}

func newHub() *hub {
	return &hub{
		subs: map[chan []byte]struct{}{},
	}
}

// handleRestart stops an app and starts it again under the app lock.
func (s *supervisor) handleRestart(w http.ResponseWriter, _ *http.Request, a *app) {
	defer s.lockApp(a.name)()

	if s.lookup(a.name) != a {
		http.Error(w, "app not found", http.StatusNotFound)
		return
	}

	a.mu.Lock()

	name := a.name

	a.mu.Unlock()
	s.drainAndStop(a, "restart")

	if err := s.startStopped(a); err != nil {
		log.Printf("restart %s: %v", name, err)

		status := http.StatusBadGateway

		if errors.Is(err, errNoComponent) {
			status = http.StatusInternalServerError
		}

		writeError(w, status, "app did not restart: "+err.Error())

		return
	}

	writeJSON(w, http.StatusOK, s.info(a))
}

// snapshot returns the current app list, newest details included.
func (s *supervisor) snapshot() []appInfo {
	// Sampling here keeps REST and SSE snapshots current; the method throttles itself.
	s.sampleAll()

	apps := s.allApps()

	sort.Slice(apps, func(i, j int) bool {
		return apps[i].name < apps[j].name
	})

	out := make([]appInfo, 0, len(apps))

	for _, a := range apps {
		out = append(out, s.info(a))
	}

	return out
}

// snapshotJSON encodes the current snapshot message. One app's invalid UTF-8 must not hide every other app.
func (s *supervisor) snapshotJSON() ([]byte, error) {
	return json.Marshal(snapshotMessage{
		Type: "snapshot",
		Apps: s.snapshot(),
	}, jsontext.AllowInvalidUTF8(true))
}

// broadcast sends the current snapshot to every SSE subscriber. Dropped messages are harmless: the next broadcast carries the newest state.
func (s *supervisor) broadcast() {
	if s.events == nil {
		return
	}

	data, err := s.snapshotJSON()
	if err != nil {
		log.Printf("encode snapshot: %v", err)
		return
	}

	s.events.publish(data)
}

// handleEvents streams app snapshots over SSE, with comment pings to keep the connection alive through proxies. EventSource cannot set headers, so browsers authenticate with the wt_token cookie instead of a bearer token.
func (s *supervisor) handleEvents(w http.ResponseWriter, r *http.Request) {
	if !requireMethod(w, r, http.MethodGet) {
		return
	}

	if _, ok := s.requireAdmin(w, r); !ok {
		return
	}

	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Accel-Buffering", "no")

	data, err := s.snapshotJSON()
	if err != nil {
		http.Error(w, "snapshot failed", http.StatusInternalServerError)
		return
	}

	if _, err := fmt.Fprintf(w, "data: %s\n\n", data); err != nil {
		return
	}

	flusher.Flush()

	messages := s.events.subscribe()

	defer s.events.unsubscribe(messages)

	ticker := time.NewTicker(20 * time.Second)

	defer ticker.Stop()

	for {
		select {
		case message, ok := <-messages:
			if !ok {
				return
			}

			if _, err := fmt.Fprintf(w, "data: %s\n\n", message); err != nil {
				return
			}

			flusher.Flush()
		case <-ticker.C:
			if _, err := fmt.Fprint(w, ": ping\n\n"); err != nil {
				return
			}

			flusher.Flush()
		case <-r.Context().Done():
			return
		}
	}
}

// writeBackups returns the app's backup overview and marks a newly created snapshot.
func (s *supervisor) writeBackups(w http.ResponseWriter, name, created string) {
	overview, err := s.backups.overview(name)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}

	overview.Created = created

	writeJSON(w, http.StatusOK, overview)
}

// handleBackupImport stores a snapshot uploaded from another installation.
func (s *supervisor) handleBackupImport(w http.ResponseWriter, r *http.Request, name string) {
	if !requireMethod(w, r, http.MethodPost) {
		return
	}

	if s.rejectOverBudget(w) {
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, maxBackupExtractBytes)

	if err := r.ParseMultipartForm(16 << 20); err != nil {
		writeError(w, http.StatusBadRequest, "parse snapshot upload: "+err.Error())
		return
	}

	if r.MultipartForm != nil {
		defer func() {
			_ = r.MultipartForm.RemoveAll()
		}()
	}

	file, _, err := r.FormFile("snapshot")
	if err != nil {
		writeError(w, http.StatusBadRequest, "missing snapshot field")
		return
	}

	defer file.Close()

	temp, err := os.CreateTemp(s.cfg.stateDir, ".import-*.tar.gz")
	if err != nil {
		writeError(w, http.StatusInternalServerError, "create import file")
		return
	}

	archive := temp.Name()

	defer os.Remove(archive)

	if _, err := io.Copy(temp, io.LimitReader(file, maxBackupExtractBytes)); err != nil {
		_ = temp.Close()

		writeError(w, http.StatusBadRequest, "read snapshot: "+err.Error())

		return
	}

	if err := temp.Close(); err != nil {
		writeError(w, http.StatusInternalServerError, "close import file")
		return
	}

	info, err := s.backups.importSnapshot(name, archive)
	if err != nil {
		s.metrics.observeBackup(name, "import", "failed")
		writeError(w, http.StatusBadRequest, "import snapshot: "+err.Error())

		return
	}

	s.metrics.observeBackup(name, "import", "success")
	s.writeBackups(w, name, info.Name)
}

func (s *supervisor) handleBackupSettings(w http.ResponseWriter, r *http.Request, name string) {
	if !requireMethod(w, r, http.MethodPut) {
		return
	}

	var settings backupSettings
	if !readJSONBody(w, r, maxBackupRequestBytes, &settings) {
		return
	}

	if err := settings.validate(); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}

	if err := s.backups.saveSettings(name, settings); err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}

	s.writeBackups(w, name, "")
}

// writeBackupError maps backup errors to their HTTP statuses.
func writeBackupError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, errNoStorageDatabase), errors.Is(err, errInvalidBackupName):
		writeError(w, http.StatusBadRequest, err.Error())
	case errors.Is(err, errBackupNotFound):
		writeError(w, http.StatusNotFound, err.Error())
	default:
		writeError(w, http.StatusInternalServerError, err.Error())
	}
}

// handleBackupDownload streams a portable tar.gz of one snapshot.
func (s *supervisor) handleBackupDownload(w http.ResponseWriter, r *http.Request, name, file string) {
	if !requireMethod(w, r, http.MethodGet) {
		return
	}

	path, err := s.backups.exportSnapshot(name, file)
	if err != nil {
		writeBackupError(w, err)
		return
	}

	defer os.Remove(path)

	w.Header().Set("Content-Type", "application/gzip")
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", file+".tar.gz"))
	http.ServeFile(w, r, path)
}

// handleBackups lists retained snapshots or creates a new one.
func (s *supervisor) handleBackups(w http.ResponseWriter, r *http.Request, name string) {
	switch r.Method {
	case http.MethodGet:
		s.writeBackups(w, name, "")
	case http.MethodPost:
		if s.rejectOverBudget(w) {
			return
		}

		info, err := s.backups.create(r.Context(), name)
		if err != nil && !errors.Is(err, errBackupUnchanged) {
			s.metrics.observeBackup(name, "create", "failed")
			writeBackupError(w, err)

			return
		}

		s.metrics.observeBackup(name, "create", "success")
		s.writeBackups(w, name, info.Name)
	default:
		w.Header().Set("Allow", "GET, POST")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

// restoreBackupLocked restores one snapshot while the caller holds the app lock. It writes its own error response and reports success.
func (s *supervisor) restoreBackupLocked(ctx context.Context, w http.ResponseWriter, name, file string) bool {
	// Legacy snapshots have no data archive; restore their database online without stopping the app.
	temp, hasData, err := s.backups.stageData(name, file)
	if err != nil {
		writeBackupError(w, err)
		return false
	}

	if temp != "" {
		defer os.RemoveAll(temp)
	}

	if !hasData {
		if err := s.backups.restore(ctx, name, file); err != nil {
			writeBackupError(w, err)
			return false
		}

		return true
	}

	// Replacing /data needs a running guest stopped; restart it afterwards, whether or not the restore worked.
	a := s.lookup(name)

	var running bool

	if a != nil {
		a.mu.Lock()

		running = a.cmd != nil && !a.exited

		a.mu.Unlock()

		if running {
			s.stop(a)
		}
	}

	// The app is stopped, so a client that disconnects must not abandon the restore halfway.
	restoreErr := s.backups.restore(context.WithoutCancel(ctx), name, file)
	if restoreErr == nil {
		restoreErr = s.backups.installData(name, temp)
	}

	var startErr error

	if running {
		if startErr = s.startStopped(a); startErr != nil {
			log.Printf("restore %s: restart: %v", name, startErr)
		}
	}

	switch {
	case restoreErr != nil && startErr != nil:
		writeBackupError(w, fmt.Errorf("%w; app did not restart: %w", restoreErr, startErr))
	case restoreErr != nil:
		writeBackupError(w, restoreErr)
	case startErr != nil:
		writeError(w, http.StatusBadGateway, "data restored but app did not restart: "+startErr.Error())
	default:
		return true
	}

	return false
}

func (s *supervisor) handleBackupRestore(w http.ResponseWriter, r *http.Request, name, file string) {
	if !requireMethod(w, r, http.MethodPost) {
		return
	}

	defer s.lockApp(name)()

	if _, ok := s.requireApp(w, r, name); !ok {
		return
	}

	if s.backups == nil {
		http.Error(w, "backups unavailable", http.StatusServiceUnavailable)
		return
	}

	if !s.restoreBackupLocked(r.Context(), w, name, file) {
		s.metrics.observeBackup(name, "restore", "failed")
		return
	}

	s.metrics.observeBackup(name, "restore", "success")
	s.writeBackups(w, name, "")
}

// handleBackupRoute serves the app's database snapshots, their policy and restores.
func (s *supervisor) handleBackupRoute(w http.ResponseWriter, r *http.Request, name, rest string) {
	if _, ok := s.requireApp(w, r, name); !ok {
		return
	}

	if s.backups == nil {
		http.Error(w, "backups unavailable", http.StatusServiceUnavailable)
		return
	}

	rest = strings.TrimPrefix(rest, "/")

	switch {
	case rest == "":
		s.handleBackups(w, r, name)
	case rest == "config":
		s.handleBackupSettings(w, r, name)
	case rest == "import":
		s.handleBackupImport(w, r, name)
	case strings.HasSuffix(rest, "/download"):
		s.handleBackupDownload(w, r, name, strings.TrimSuffix(rest, "/download"))
	case strings.HasSuffix(rest, "/restore"):
		s.handleBackupRestore(w, r, name, strings.TrimSuffix(rest, "/restore"))
	default:
		http.Error(w, "unknown endpoint", http.StatusNotFound)
	}
}
