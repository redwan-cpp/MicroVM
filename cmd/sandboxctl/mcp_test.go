package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestCapLog: a log that grows past its cap during a session is emptied,
// with a note, and the writer's next line (O_APPEND, as the daemon's)
// lands at its new start; when the session ends, capLog closes its file.
func TestCapLog(t *testing.T) {
	f, path, err := openAutostartLog(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	// The daemon's copy of the file.
	daemonLog, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0) //nolint:gosec // G304: the test's own file
	if err != nil {
		t.Fatal(err)
	}
	defer daemonLog.Close() //nolint:errcheck // test

	stop := make(chan struct{})
	done := make(chan struct{})
	go func() { capLog(f, 100, 10*time.Millisecond, stop, nil); close(done) }()

	if _, err := daemonLog.WriteString(strings.Repeat("x", 150) + "\n"); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		data, err := os.ReadFile(path) //nolint:gosec // G304: the test's own file
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(data), "the log reached 151 bytes and was emptied") && !strings.Contains(string(data), "xxx") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the log was not emptied: %q", data)
		}
		time.Sleep(10 * time.Millisecond)
	}
	if _, err := daemonLog.WriteString("next line\n"); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path) //nolint:gosec // G304: the test's own file
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(string(data), "emptied\nnext line\n") || strings.ContainsRune(string(data), 0) {
		t.Errorf("after emptying: %q", data)
	}

	// A log under the cap is left alone.
	time.Sleep(50 * time.Millisecond)
	if again, _ := os.ReadFile(path); string(again) != string(data) { //nolint:gosec // G304: the test's own file
		t.Errorf("a log under its cap changed: %q", again)
	}

	close(stop)
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("capLog did not end")
	}
	if err := f.Close(); err == nil {
		t.Error("capLog left its file open")
	}
	if filepath.Base(path) != autostartLogName {
		t.Errorf("log path %s", path)
	}
}

// TestCapLogLeavesADeadDaemonsLog: once the daemon has exited, its log is
// never emptied, however big: its last lines may say why it died.
func TestCapLogLeavesADeadDaemonsLog(t *testing.T) {
	f, path, err := openAutostartLog(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	crash := strings.Repeat("panic: something\n", 20) // 340 bytes, over the cap
	if err := os.WriteFile(path, []byte(crash), 0o600); err != nil {
		t.Fatal(err)
	}
	daemonDone := make(chan struct{})
	close(daemonDone)
	done := make(chan struct{})
	go func() { capLog(f, 100, time.Millisecond, make(chan struct{}), daemonDone); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("capLog did not end when the daemon had exited")
	}
	if data, err := os.ReadFile(path); err != nil || string(data) != crash { //nolint:gosec // G304: the test's own file
		t.Errorf("the dead daemon's log: %q, %v", data, err)
	}
	if err := f.Close(); err == nil {
		t.Error("capLog left its file open")
	}
}
