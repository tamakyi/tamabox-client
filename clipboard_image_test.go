//go:build windows

package main

import (
	"encoding/binary"
	"image/color"
	"testing"

	"github.com/lxn/win"
)

func TestDecodeClipboardImage32BitBottomUp(t *testing.T) {
	// 2x2 32bpp BI_RGB，自下而上存储：底行蓝色、顶行红色。
	raw := make([]byte, 40+2*8)
	binary.LittleEndian.PutUint32(raw[0:4], 40)
	binary.LittleEndian.PutUint32(raw[4:8], 2)
	binary.LittleEndian.PutUint32(raw[8:12], 2)
	binary.LittleEndian.PutUint16(raw[12:14], 1)
	binary.LittleEndian.PutUint16(raw[14:16], 32)
	binary.LittleEndian.PutUint32(raw[16:20], win.BI_RGB)
	// 第 1 行（offset 40）是底行：B,G,R,A = 255,0,0,255 (blue)
	for i := 0; i < 2; i++ {
		copy(raw[40+i*4:], []byte{255, 0, 0, 255})
	}
	// 第 2 行（offset 48）是顶行：red
	for i := 0; i < 2; i++ {
		copy(raw[40+8+i*4:], []byte{0, 0, 255, 255})
	}
	img, err := decodeClipboardImage(raw)
	if err != nil {
		t.Fatal(err)
	}
	if img.Bounds().Dx() != 2 || img.Bounds().Dy() != 2 {
		t.Fatalf("bounds = %v", img.Bounds())
	}
	top := color.NRGBAModel.Convert(img.At(0, 0)).(color.NRGBA)
	bottom := color.NRGBAModel.Convert(img.At(0, 1)).(color.NRGBA)
	if top.R != 255 || top.B != 0 || top.A != 255 {
		t.Fatalf("top pixel = %+v, want red", top)
	}
	if bottom.B != 255 || bottom.R != 0 || bottom.A != 255 {
		t.Fatalf("bottom pixel = %+v, want blue", bottom)
	}
}
