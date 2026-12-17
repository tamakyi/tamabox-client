//go:build !windows

package main

import webview "github.com/webview/webview_go"

func installLocalAssetInterceptor(webview.WebView) bool { return false }
