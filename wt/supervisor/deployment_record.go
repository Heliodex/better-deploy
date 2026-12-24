// Recording and history accounting for retained deployment bundles.

package main

import (
	"log"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// deploymentMetadata fills the history entry for a successful bundle.
func deploymentMetadata(previous deploymentInfo, id string, now time.Time, record componentRecord, static map[string]string, total int64, artifact artifactInfo) deploymentInfo {
	digest, size, _ := record.digest()

	if previous.QueuedAt.IsZero() {
		previous.QueuedAt = now
	}

	if previous.StartedAt.IsZero() {
		previous.StartedAt = now
	}

	previous.ID = id
	previous.DeployedAt = now
	previous.FinishedAt = now
	previous.Digest = digest
	previous.Size = size
	previous.WasmDigest = record.wasmDigest
	previous.WasmBytes = record.wasmSize

	if record.nativeDigest != "" {
		previous.Runtime = runtimeNative
	} else {
		previous.Runtime = artifact.Wasmtime
	}

	previous.Target = artifact.Target
	previous.Rebuildable = record.files["main.wasm"] != ""
	previous.Bytes = total
	previous.Blobs = record.files
	previous.Static = static
	previous.Status = deploymentStatusOK
	previous.Error = ""

	return previous
}

// failureText bounds an error for history and replaces invalid UTF-8, which app output can contain and JSON rejects.
func failureText(message string) string {
	if len(message) > deploymentErrorBytes {
		message = message[:deploymentErrorBytes] + "…"
	}

	return strings.ToValidUTF8(message, "\uFFFD")
}

// recordFailure keeps a failed deploy attempt in history as metadata only. It has no bundle, so it can never be rolled back to, but the panel can show why the deploy did not replace the running version.
func (m *deploymentManager) recordFailure(app, digest, message string) (deploymentInfo, error) {
	id, now, err := m.newID(app)
	if err != nil {
		return deploymentInfo{}, err
	}

	temp, err := os.MkdirTemp(m.appDir(app), ".failure-")
	if err != nil {
		return deploymentInfo{}, err
	}

	defer os.RemoveAll(temp)

	recorded := deploymentInfo{
		ID: id,
		DeployedAt: now,
		Digest: digest,
		Status: deploymentStatusFail,
		Error: failureText(message),
	}

	if err := writeDeploymentMeta(temp, recorded); err != nil {
		return deploymentInfo{}, err
	}

	if err := os.Rename(temp, filepath.Join(m.appDir(app), id)); err != nil {
		return deploymentInfo{}, err
	}

	if err := m.prune(app); err != nil {
		log.Printf("deploy history %s: prune: %v", app, err)
	}

	return recorded, nil
}

// installRecord moves a staged entry to dst. An existing run is filled in place with its metadata last, so status and log readers never find it missing.
func installRecord(temp, dst string) error {
	if !existsPath(dst) {
		return os.Rename(temp, dst)
	}

	entries, err := os.ReadDir(temp)
	if err != nil {
		return err
	}

	for _, entry := range entries {
		if entry.Name() == deploymentMetaName {
			continue
		}

		if err := os.Rename(filepath.Join(temp, entry.Name()), filepath.Join(dst, entry.Name())); err != nil {
			return err
		}
	}

	return os.Rename(filepath.Join(temp, deploymentMetaName), filepath.Join(dst, deploymentMetaName))
}

// recordAt materialises a successful bundle into an existing deployment id, keeping its log and queue timestamps.
func (m *deploymentManager) recordAt(app, id string, previous deploymentInfo, source string) (deploymentInfo, error) {
	if err := validDeploymentID(id); err != nil {
		return deploymentInfo{}, err
	}

	temp, err := os.MkdirTemp(m.appDir(app), ".record-")
	if err != nil {
		return deploymentInfo{}, err
	}

	defer os.RemoveAll(temp)

	artifact, _ := readArtifact(source)
	record, static, total, err := m.stageDeployment(app, source, temp)

	if err != nil {
		return deploymentInfo{}, err
	}

	now := time.Now().UTC()
	recorded := deploymentMetadata(previous, id, now, record, static, total, artifact)

	if err := writeDeploymentMeta(temp, recorded); err != nil {
		return deploymentInfo{}, err
	}

	if err := installRecord(temp, filepath.Join(m.appDir(app), id)); err != nil {
		return deploymentInfo{}, err
	}

	if err := m.prune(app); err != nil {
		log.Printf("deploy history %s: prune: %v", app, err)
	}

	return recorded, nil
}

// record copies a bundle into history under a new deployment id.
func (m *deploymentManager) record(app, source string) (deploymentInfo, error) {
	id, now, err := m.newID(app)
	if err != nil {
		return deploymentInfo{}, err
	}

	return m.recordAt(app, id, deploymentInfo{
		QueuedAt: now,
	}, source)
}

// historyBytes returns cached on-disk deployment history size, counting shared artifacts once.
func (s *supervisor) historyBytes(a *app) int64 {
	if s.deployments == nil {
		return 0
	}

	bytes, err := a.history.get(func() (int64, error) {
		return s.deployments.usage(a.name)
	})
	if err != nil {
		log.Printf("app %s: deployment history usage: %v", a.name, err)
	}

	return bytes
}

// resetHistoryUsage invalidates the cached deployment history size for an app.
func (s *supervisor) resetHistoryUsage(name string) {
	if a := s.lookup(name); a != nil {
		a.history.reset()
	}
}

// recordDeployment stores a deployed bundle in history and invalidates its size cache.
func (s *supervisor) recordDeployment(name, dir string) {
	if s.deployments == nil {
		return
	}

	if _, err := s.deployments.record(name, dir); err != nil {
		log.Printf("deploy history %s: %v", name, err)
	}

	s.resetHistoryUsage(name)
}

// recordDeploymentFailure adds a failed deploy attempt to history, with secrets redacted like the app's own errors.
func (s *supervisor) recordDeploymentFailure(name, digest string, cause error) {
	if s.deployments == nil || cause == nil {
		return
	}

	message := s.redactAppText(name, cause.Error())

	if _, err := s.deployments.recordFailure(name, digest, message); err != nil {
		log.Printf("deploy history %s: %v", name, err)
	}

	s.resetHistoryUsage(name)
}
