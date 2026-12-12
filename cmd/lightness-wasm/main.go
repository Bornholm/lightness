// Command lightness-wasm is the WebAssembly module of the workspace: the
// hardness shell on a filesystem that enforces write after read.
//
// It keeps the exports and imports of the hardness module, so the JavaScript
// host of hardness loads it unchanged. See internal/sandbox for what differs
// in the requests.
//
// Build it with make wasm: the stack size and the memory cap passed to TinyGo
// are part of what bounds a script.
package main

import (
	"unsafe"

	"github.com/bornholm/hardness/api"
	"github.com/bornholm/lightness/internal/sandbox"
)

var (
	module = &sandbox.Module{Host: host}
	// buffers pins the memory handed to the host until it frees it.
	buffers = map[uint32][]byte{}
	// response pins the last response until the next call.
	response []byte
)

//go:wasmexport hardness_alloc
func hardnessAlloc(size uint32) uint32 {
	if size == 0 {
		size = 1
	}

	buf := make([]byte, size)
	ptr := uint32(uintptr(unsafe.Pointer(&buf[0])))
	buffers[ptr] = buf

	return ptr
}

//go:wasmexport hardness_free
func hardnessFree(ptr uint32) {
	delete(buffers, ptr)
}

//go:wasmexport hardness_version
func hardnessVersion() uint32 { return api.ProtocolVersion }

// hardnessCall runs the JSON request stored in the size first bytes of the
// buffer at ptr and returns the location of the JSON response as
// (pointer << 32) | length. The response stays valid until the next call.
//
//go:wasmexport hardness_call
func hardnessCall(ptr, size uint32) uint64 {
	buf, ok := buffers[ptr]

	switch {
	case !ok:
		response = []byte(`{"v":1,"ok":false,"error":"the request is not in a buffer of hardness_alloc"}`)
	case uint64(size) > uint64(len(buf)):
		response = []byte(`{"v":1,"ok":false,"error":"the request is longer than its buffer"}`)
	default:
		response = module.Handle(buf[:size])
	}

	return uint64(uintptr(unsafe.Pointer(&response[0])))<<32 | uint64(len(response))
}

func main() {}
