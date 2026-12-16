package main

import (
	_ "embed"
	"encoding/base64"
	"html/template"
)

//go:embed logo.png
var logoPNG []byte

//go:embed logo.ico
var logoICO []byte

// logoDataURI 把客户端 Logo 内嵌为 data URI，离线引导页/导入页/站点管理页无需外部资源即可显示。
// 必须是 template.URL：html/template 默认会过滤 data: 图片地址，导致 src 变成 #ZgotmplZ。
var logoDataURI = template.URL("data:image/png;base64," + base64.StdEncoding.EncodeToString(logoPNG))
