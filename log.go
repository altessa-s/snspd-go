// Copyright 2026 ALTESSA SOLUTIONS INC.
// Use of this source code is governed by an MIT-style license that can be
// found in the LICENSE file.

package snspd

/*
#include "snspd/log.h"

void spdgo_log_install(void);
*/
import "C"

import (
	"strconv"
	"sync"
	"sync/atomic"
)

// LogLevel distinguishes retained unfamiliar details from a failed open.
type LogLevel int

// The log levels.
const (
	LogDebug LogLevel = iota
	LogError
)

// String names the level and retains unknown numbers in its fallback.
func (l LogLevel) String() string {
	if l == LogError {
		return "error"
	}
	if l == LogDebug {
		return "debug"
	}
	return "log_level(" + strconv.Itoa(int(l)) + ")"
}

// logHandler is what the C sink calls through. Read on whichever thread is
// opening and swapped by SetLogger, hence atomic; nil drops every line.
var logHandler atomic.Pointer[func(LogLevel, string)]

// logInstall installs the C sink once per process. The C library retains
// every distinct sink/context pair it is given for the life of the process;
// one install is all that is needed, so the sink stays installed and the Go
// handler decides whether a line is delivered. If the first installation
// fails to allocate, logging stays disabled for the process: the C API
// reports no installation result and sync.Once does not retry.
var logInstall sync.Once

// SetLogger names the function the reader's diagnostics go to, for the whole
// process; nil goes back to silence, which is the default. It may be called
// at any time, from any goroutine.
//
// Each line is handed to the handler on a separate goroutine after the open
// that produced it has freed its C storage and released the Open gate, and
// before Open returns. Unlike snnote and snrender, the lines wait for C to
// return, because a handler run under the gate could not open another
// drawing. Concurrent opens may call the handler concurrently, so it must
// synchronize shared state. A handler that panics or exits with
// runtime.Goexit loses only that line; Open still returns its result. Open
// waits for the handler to return, so a handler must not wait for that call
// to Open. A line goes to the handler that was set when C produced it, so a
// line already in flight may still be delivered after SetLogger, SetLogger(nil)
// included, returns.
//
// Once a logger has been set, the C sink stays installed even while the
// handler is nil: the C library still formats its lines, a few dozen bytes
// each, built only where something was lost or unknown, and the Go side
// drops them.
//
// The handler may call Open; the nested open's lines reach the handler too,
// so a handler that opens must guard against recursion itself, for example
// by silencing before it does.
//
// Messages never contain drawing content, paths or names: they are fixed,
// content-free descriptions.
func SetLogger(handler func(level LogLevel, message string)) {
	if handler == nil {
		logHandler.Store(nil)
		return
	}
	logHandler.Store(&handler)
	logInstall.Do(func() {
		C.spdgo_log_install()
	})
}

// spdgoLog is the callback the C library calls for each diagnostic. It queues the line for
// delivery to the installed logger.
//
//export spdgoLog
func spdgoLog(level C.int, message *C.char) {
	handler := logHandler.Load()
	if handler == nil {
		return
	}
	// spd_open is the only diagnostic producer and runs under openMu. Copy
	// both the line and its selected handler before C returns, but invoke user
	// code only after conversion/free and unlock so Open can be reentered.
	pendingLogs = append(pendingLogs, logLine{*handler, LogLevel(level), C.GoString(message)})
}

// logLine is one diagnostic with the handler that was installed when it was produced.
type logLine struct {
	handler func(LogLevel, string)
	level   LogLevel
	message string
}

var pendingLogs []logLine // guarded by openMu

// deliver calls the handler on its own goroutine and waits for it, so that a handler that panics
// or exits does not take the caller with it.
func (line logLine) deliver() {
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer func() { _ = recover() }()
		line.handler(line.level, line.message)
	}()
	<-done
}
