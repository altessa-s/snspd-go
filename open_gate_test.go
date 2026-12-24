// Copyright 2026 ALTESSA SOLUTIONS INC.
// Use of this source code is governed by an MIT-style license that can be
// found in the LICENSE file.

package snspd

import (
	"os"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

// TestOpenWaitsOutsideC holds the open lock and pins that further calls to Open wait in Go, not
// inside C, until it is released.
func TestOpenWaitsOutsideC(t *testing.T) {
	data, err := os.ReadFile("testdata/fixtures/valid.spd")
	if err != nil {
		t.Fatal(err)
	}

	opts := DefaultOptions()

	openMu.Lock()

	var finished sync.WaitGroup

	defer func() {
		openMu.Unlock()
		finished.Wait()
	}()

	before := runtime.NumCgoCall()
	ids := make(chan string, 64)

	for i := range 64 {
		finished.Add(1)
		go func() {
			defer finished.Done()

			options := &opts
			if i%2 == 0 {
				options = nil
			}

			ids <- goroutineID()

			if _, err := Open(data, options); err != nil {
				t.Errorf("Open: %v", err)
			}
		}()
	}

	callers := make(map[string]bool, 64)
	for range 64 {
		callers[<-ids] = true
	}
	// Require every caller to be blocked in Open at the mutex, rather than
	// assuming a scheduling delay was long enough. The callers are told
	// apart by the numbers they reported, not by how the compiler names
	// their closure. Grow the snapshot buffer if needed so unrelated
	// goroutines cannot truncate the evidence.
	deadline := time.Now().Add(10 * time.Second)

	buf := make([]byte, 64*1024)
	for {
		n := runtime.Stack(buf, true)
		if n == len(buf) {
			buf = make([]byte, 2*len(buf))
			continue
		}

		blocked := 0

		for _, stack := range strings.Split(string(buf[:n]), "\n\n") {
			id, state, _ := strings.Cut(strings.TrimPrefix(stack, "goroutine "), " ")
			if callers[id] && strings.HasPrefix(state, "[sync.Mutex.Lock") &&
				strings.Contains(stack, "github.com/altessa-s/snspd-go.Open(") {
				blocked++
			}
		}

		if blocked == 64 {
			break
		}

		if time.Now().After(deadline) {
			t.Fatalf("only %d of 64 Opens blocked at the Go gate", blocked)
		}

		time.Sleep(time.Millisecond)
	}
	// Windows syscalls also increment the global cgo counter. The stack
	// assertion above verifies the gate there without counting those calls.
	if got := runtime.NumCgoCall() - before; runtime.GOOS != "windows" && got != 0 {
		t.Errorf("queued Opens entered C %d times", got)
	}
}

// goroutineID returns the number runtime.Stack prints for the calling
// goroutine, the word after "goroutine" on the first line of its trace.
func goroutineID() string {
	buf := make([]byte, 64)
	n := runtime.Stack(buf, false)
	id, _, _ := strings.Cut(strings.TrimPrefix(string(buf[:n]), "goroutine "), " ")

	return id
}
