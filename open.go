// Copyright 2026 ALTESSA SOLUTIONS INC.
// Use of this source code is governed by an MIT-style license that can be
// found in the LICENSE file.

package snspd

/*
#include "snspd/snspd.h"
*/
import "C"

import (
	"math"
	"sync"
	"unsafe"
)

// Open reads a complete self-contained SQLite snapshot and copies all model
// data, strings, PNGs, thumbnail and config into Go memory before freeing C
// storage. The input must remain unchanged until Open returns. No connection or
// pointer to the input survives. opts == nil selects DefaultOptions.
// Parsing and conversion are serialized; waiting calls park in Go before any
// C input allocation. Logging runs after C storage and the gate are released.
func Open(data []byte, opts *Options) (*Drawing, error) {
	options, err := cOptions(opts)
	if err != nil {
		return nil, err
	}
	var out *Drawing
	var logs []logLine
	func() {
		openMu.Lock()
		defer openMu.Unlock()
		defer func() {
			logs, pendingLogs = pendingLogs, nil
		}()
		out, err = openDrawing(data, options)
	}()
	for _, line := range logs {
		line.deliver()
	}
	return out, err
}

// openMu bounds live C input/model storage and parks waiters outside cgo.
// It also protects pendingLogs, written by the synchronous C log sink.
var openMu sync.Mutex

// openDrawing opens data with the C library under the open lock and converts the result to a
// Drawing, freeing the C drawing before it returns.
func openDrawing(data []byte, options *C.spd_options) (*Drawing, error) {
	var drawing *C.spd_drawing
	var detail C.spd_error
	size := len(data)
	if size == 0 {
		data = emptyInput[:]
	}

	// Keep the indexed slice visible to cgo so it checks only the bytes,
	// even when the backing array is a field beside unrelated Go pointers.
	status := C.spd_open(unsafe.Pointer(&data[0]), C.size_t(size), options, &drawing, &detail)
	if err := errorOf(status, &detail); err != nil {
		return nil, err
	}
	defer C.spd_drawing_free(drawing)
	var c converter
	out := c.drawing(drawing)
	if c.err != nil {
		return nil, c.err
	}
	return out, nil
}

// emptyInput stands in for the bytes of an empty slice, so that empty input reaches the format
// checker as a valid zero-length buffer.
// Empty input reaches the format checker as a valid, zero-length buffer.
var emptyInput [1]byte

// converter copies a C drawing into Go values and keeps the first error it meets.
type converter struct{ err error }

// length converts a C count to an int. A count too large for an int is kept as the converter's
// error and the result is 0.
func (c *converter) length(n C.size_t, what string) int {
	if c.err != nil {
		return 0
	}

	v, err := goLength(n, what)
	if err != nil {
		c.err = err
	}

	return v
}

// goLength converts a C count or length to a Go int, refusing one past
// math.MaxInt.
func goLength(n C.size_t, what string) (int, error) {
	if uint64(n) > math.MaxInt {
		return 0, errTooLarge(what)
	}

	return int(n), nil
}

// view returns a Go slice over count elements at p without copying. The slice is valid only during
// conversion, while the C drawing is alive.
// Views are used only during conversion, while the C drawing is still alive.
func view[T any](c *converter, p *T, count C.size_t) []T {
	n := c.length(count, "array length")
	if c.err != nil || n == 0 {
		return nil
	}
	if p == nil || uintptr(n) > uintptr(math.MaxInt)/unsafe.Sizeof(*p) {
		c.err = &Error{Status: StatusMalformed, Message: "invalid model storage"}
		return nil
	}
	return unsafe.Slice(p, n)
}

// bytes copies a C byte buffer to a Go slice, or returns nil when it is null.
func (c *converter) bytes(v C.spd_bytes) []byte {
	data := view(c, (*byte)(unsafe.Pointer(v.data)), v.size)
	if v.data == nil || c.err != nil {
		return nil
	}
	out := make([]byte, len(data))
	copy(out, data)
	return out
}

// text copies a C string to a Go string, keeping embedded NULs.
func (c *converter) text(v C.spd_string) string {
	return string(view(c, (*byte)(unsafe.Pointer(v.data)), v.length))
}

// optionalText copies a C string to a string pointer, or returns nil when it is null.
func (c *converter) optionalText(v C.spd_string) *string {
	s := c.text(v)
	if v.data == nil || c.err != nil {
		return nil
	}
	return &s
}

// drawing converts a C drawing to a Drawing with its canvas, configuration and layers. It fails
// when v is nil.
func (c *converter) drawing(v *C.spd_drawing) *Drawing {
	if v == nil {
		c.err = &Error{Status: StatusMalformed, Message: "missing drawing"}
		return nil
	}
	a := v.canvas
	d := &Drawing{Canvas: Canvas{
		Width: float64(a.width), Height: float64(a.height), PPI: float64(a.ppi),
		ViewportX: float64(a.viewport_x), ViewportY: float64(a.viewport_y), ViewportScale: float64(a.viewport_scale),
		HasWidth: bool(a.has_width), HasHeight: bool(a.has_height), HasPPI: bool(a.has_ppi),
		HasViewportX: bool(a.has_viewport_x), HasViewportY: bool(a.has_viewport_y), HasViewportScale: bool(a.has_viewport_scale),
		FormatVersion: c.optionalText(a.fmt_ver), PaperMode: c.optionalText(a.paper_mode), TemplateName: c.optionalText(a.template_name),
		TemplateInfo: c.optionalText(a.template_info), AppVersion: c.optionalText(a.app_version), Thumbnail: c.bytes(a.thumbnail),
		TemplateData: c.bytes(a.template_data),
	}, ExtraTableCount: c.length(v.extra_table_count, "extra table count"),
		UnknownLayerFieldCount: c.length(v.unknown_layer_field_count, "unknown field count"),
		InvalidTileCount:       c.length(v.invalid_tile_count, "invalid tile count"),
		UnknownFormat:          bool(v.unknown_format), HadWALHeader: bool(v.had_wal_header)}
	layers := view(c, v.layers, v.layer_count)
	d.Layers = make([]Layer, len(layers))
	for i, l := range layers {
		out := &d.Layers[i]
		*out = Layer{ID: uint64(l.id), Field3: uint64(l.field3), Field4: uint64(l.field4),
			HasField3: bool(l.has_field3), HasField4: bool(l.has_field4), UnknownFieldCount: c.length(l.unknown_field_count, "unknown field count"),
			Raw: c.bytes(l.raw)}
		out.Name = c.text(l.name)
		tiles := view(c, l.tiles, l.tile_count)
		out.Tiles = make([]Tile, len(tiles))
		for j, t := range tiles {
			out.Tiles[j] = Tile{TID: int64(t.tid), TX: uint64(t.tx), TY: uint32(t.ty), PNG: c.bytes(t.png), HasExpectedIHDR: bool(t.has_expected_ihdr)}
		}
	}
	entries := view(c, v.config, v.config_count)
	d.Config = make([]ConfigEntry, len(entries))
	for i, e := range entries {
		out := &d.Config[i]
		*out = ConfigEntry{IsNull: bool(e.is_null), IsText: bool(e.is_text)}
		if !out.IsNull {
			out.Value = c.bytes(e.value)
		}
		out.Key = c.text(e.key)
	}
	return d
}
