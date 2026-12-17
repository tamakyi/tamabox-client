//go:build windows

package main

/*
#include <stdlib.h>
*/
import "C"

import "unsafe"

//export tbResolveLocalAsset
func tbResolveLocalAsset(uri *C.char) *C.char {
	if uri == nil {
		return nil
	}
	path, ok := resolveLocalAsset(C.GoString(uri))
	if !ok {
		return nil
	}
	return C.CString(path)
}

//export tbFreeLocalCString
func tbFreeLocalCString(p *C.char) {
	if p != nil {
		C.free(unsafe.Pointer(p))
	}
}
