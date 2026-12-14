// Command lightness-wasm is the WebAssembly module of the workspace: the
// hardness shell on a filesystem that enforces write after read.
//
// It keeps the exports and imports of the hardness module, so the JavaScript
// host of hardness loads it unchanged. See internal/sandbox for what differs
// in the requests.
//
// Build it with make wasm: the memory cap it writes into the module, and the
// limits of limits_wasip1.go, are part of what bounds a script.
package main

import (
	"encoding/json"
	"unsafe"

	"github.com/bornholm/hardness/api"
	"github.com/bornholm/lightness/internal/sandbox"
)

var (
	module = &sandbox.Module{Host: host, Modules: modules}
	// buffers pins the memory handed to the host until it frees it.
	buffers = map[uint32][]byte{}
	// response pins the last response until the next call, payload its
	// payload.
	response []byte
	payload  []byte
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
// The content a restore_write request writes is in the payloadSize first
// bytes of the buffer at payloadPtr, another buffer of hardnessAlloc. Both
// are 0 for the other requests.
//
//go:wasmexport hardness_call
func hardnessCall(ptr, size, payloadPtr, payloadSize uint32) uint64 {
	response, payload = answer(ptr, size, payloadPtr, payloadSize)

	return locate(response)
}

// hardnessPayload returns the location of the content the last response
// carries besides its JSON, such as the one of a read_chunk request, as
// (pointer << 32) | length, or 0 when there is none. It stays valid until
// the next call.
//
//go:wasmexport hardness_payload
func hardnessPayload() uint64 {
	if len(payload) == 0 {
		return 0
	}

	return locate(payload)
}

func answer(ptr, size, payloadPtr, payloadSize uint32) ([]byte, []byte) {
	buf, ok := buffers[ptr]

	switch {
	case !ok:
		return failure("the request is not in a buffer of hardness_alloc"), nil
	case uint64(size) > uint64(len(buf)):
		return failure("the request is longer than its buffer"), nil
	}

	var in []byte

	if payloadSize > 0 {
		pbuf, ok := buffers[payloadPtr]

		switch {
		case !ok:
			return failure("the payload is not in a buffer of hardness_alloc"), nil
		case uint64(payloadSize) > uint64(len(pbuf)):
			return failure("the payload is longer than its buffer"), nil
		}

		in = pbuf[:payloadSize]
	}

	return module.HandleWithPayload(buf[:size], in)
}

// failure is the response to a request that did not reach the module.
func failure(message string) []byte {
	out, _ := json.Marshal(api.Response{Version: api.ProtocolVersion, Error: message})

	return out
}

func locate(b []byte) uint64 {
	return uint64(uintptr(unsafe.Pointer(&b[0])))<<32 | uint64(len(b))
}

func main() {}
