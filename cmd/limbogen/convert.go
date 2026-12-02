// This file implements limbogen's JSON->NBT converter. It has no network or
// filesystem concerns so it can be unit-tested fully offline (see
// convert_test.go) — main.go is the only caller.
package main

import (
	"fmt"
	"math"

	"mchost/internal/limbo/nbt"
)

// SUPERSEDED: nothing in limbogen calls this any more. Registry blobs are now
// captured verbatim from a real server (capture.go) because deriving them from
// data files got the wire wrong in ways JSON cannot express — a float field that
// happens to hold 0.0 is indistinguishable from an int here, and a real 1.21.11
// client rejected the resulting stream. The code and its fixture tests are kept
// as a working JSON->NBT converter; they are no longer on the path that produces
// what we send to players.
//
// convertJSON converts one JSON value, as decoded by encoding/json.Unmarshal
// into interface{}, into a network NBT tag using the task-E2-brief coercion
// rules:
//
//   - bool   -> TAG_Byte (1 for true, 0 for false)
//   - number -> TAG_Int if it has no fractional part and fits in an int32,
//     TAG_Double otherwise
//   - string -> TAG_String
//   - array  -> TAG_List; if ANY element is a non-integral number, every
//     numeric element in that array is widened to TAG_Double first — a
//     TAG_List's elements must all share one tag id, so a list holding both
//     an int-shaped 0 and a float-shaped 0.5 has to pick one numeric width
//     for every entry
//   - object -> TAG_Compound, recursively; key order does not matter here
//     since nbt.Compound sorts keys on write
//
// nil and any other JSON shape are a data-source anomaly, not something to
// coerce silently: convertJSON panics with the offending value so a broken
// registry fixture fails loudly (crashes the generator run) instead of
// quietly emitting garbage NBT into a committed blob.
func convertJSON(v interface{}) nbt.Tag {
	switch t := v.(type) {
	case bool:
		return convertBool(t)
	case float64:
		return convertNumber(t)
	case string:
		return nbt.String(t)
	case []interface{}:
		return convertArray(t)
	case map[string]interface{}:
		return convertObject(t)
	default:
		panic(fmt.Sprintf("convertJSON: unsupported JSON value %#v (%T)", v, v))
	}
}

func convertBool(b bool) nbt.Tag {
	if b {
		return nbt.Byte(1)
	}
	return nbt.Byte(0)
}

// isIntegral reports whether f is finite and has no fractional part.
func isIntegral(f float64) bool {
	return !math.IsInf(f, 0) && !math.IsNaN(f) && f == math.Trunc(f)
}

func convertNumber(f float64) nbt.Tag {
	if isIntegral(f) && f >= math.MinInt32 && f <= math.MaxInt32 {
		return nbt.Int(int32(f))
	}
	return nbt.Double(f)
}

// convertArray converts a JSON array to TAG_List, applying the
// widen-numeric-members-to-Double rule documented on convertJSON.
func convertArray(arr []interface{}) nbt.Tag {
	widen := false
	for _, e := range arr {
		if f, ok := e.(float64); ok && !isIntegral(f) {
			widen = true
			break
		}
	}
	tags := make([]nbt.Tag, len(arr))
	for i, e := range arr {
		if f, ok := e.(float64); ok && widen {
			tags[i] = nbt.Double(f)
			continue
		}
		tags[i] = convertJSON(e)
	}
	return nbt.List(tags...)
}

func convertObject(obj map[string]interface{}) nbt.Tag {
	kv := make(map[string]nbt.Tag, len(obj))
	for k, val := range obj {
		kv[k] = convertJSON(val)
	}
	return nbt.Compound(kv)
}
