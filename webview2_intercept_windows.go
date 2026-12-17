//go:build windows

package main

/*
#cgo CXXFLAGS: -std=c++17 -I${SRCDIR}/third_party/webview2
#cgo LDFLAGS: -lole32 -lshlwapi -luuid
extern int tbInstallLocalAssetInterceptor(void *webview);
*/
import "C"

import (
	"reflect"
	"unsafe"

	webview "github.com/webview/webview_go"
)

// installLocalAssetInterceptor 在 WebView2 上注册本地资源拦截；失败时无需处理，
// 页面会自然退回网络加载。
func installLocalAssetInterceptor(w webview.WebView) bool {
	handle := webviewNativeHandle(w)
	if handle == nil {
		return false
	}
	return C.tbInstallLocalAssetInterceptor(handle) != 0
}

// webviewNativeHandle 取 webview_go 内部持有的 webview_t（包未导出该字段，按其单字段结构读取）。
func webviewNativeHandle(w webview.WebView) unsafe.Pointer {
	v := reflect.ValueOf(w)
	if v.Kind() == reflect.Ptr {
		v = v.Elem()
	}
	if v.Kind() != reflect.Struct {
		return nil
	}
	f := v.FieldByName("w")
	if !f.IsValid() {
		return nil
	}
	if f.Kind() != reflect.Ptr && f.Kind() != reflect.UnsafePointer {
		return nil
	}
	return *(*unsafe.Pointer)(unsafe.Pointer(f.UnsafeAddr()))
}
