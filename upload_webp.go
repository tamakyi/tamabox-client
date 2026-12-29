package main

import (
	"bytes"
	"encoding/binary"
	"image"
	"image/color"
	"image/draw"
	"math"
	"os"
	"path/filepath"
	"strings"

	"github.com/gen2brain/webp"
	xdraw "golang.org/x/image/draw"
)

const (
	// 与服务端 storage.GeneralEncodeSpec 对齐：长边 1600、质量 80。
	// 客户端先转好 WebP，服务端看到合规 WebP 会直接透传，不再二次编码。
	uploadWebPMaxSide = 1600
	uploadWebPQuality = 80
)

// prepareUploadImage 在上传前把静态图片转成 WebP，返回实际上传路径、表单文件名与清理函数。
// 已经是合规 WebP、GIF（需保留动画交给服务端 gif2webp）、转换失败或转换后不变小时，
// 原样返回原路径，由服务端兜底处理。
func prepareUploadImage(path string) (uploadPath, uploadName string, cleanup func()) {
	originalName := filepath.Base(path)
	noop := func() {}
	data, err := os.ReadFile(path)
	if err != nil {
		return path, originalName, noop
	}
	cfg, format, cfgErr := image.DecodeConfig(bytes.NewReader(data))
	if cfgErr != nil || cfg.Width <= 0 || cfg.Height <= 0 {
		return path, originalName, noop
	}
	// GIF（可能是动图）不能走 canvas/Bitmap 式静态重编码，否则会丢帧。
	if format == "gif" {
		return path, originalName, noop
	}
	if format == "webp" && fitsWithinSide(cfg.Width, cfg.Height, uploadWebPMaxSide) {
		return path, originalName, noop
	}

	img, _, decErr := image.Decode(bytes.NewReader(data))
	if decErr != nil {
		return path, originalName, noop
	}
	if format == "jpeg" {
		// WebP 编码会丢弃 EXIF，必须在转码前把方向烘进像素。
		img = applyJPEGOrientation(img, jpegOrientation(data))
	}
	b := img.Bounds()
	if !fitsWithinSide(b.Dx(), b.Dy(), uploadWebPMaxSide) {
		img = resizeToFit(img, uploadWebPMaxSide)
	}

	var buf bytes.Buffer
	if err := webp.Encode(&buf, img, webp.Options{Quality: uploadWebPQuality}); err != nil {
		return path, originalName, noop
	}
	// 与服务端回退策略一致：转换后没变小就保留原图，避免上传反而变大。
	if buf.Len() >= len(data) {
		return path, originalName, noop
	}

	tmp, err := os.CreateTemp("", "tamabox-upload-*.webp")
	if err != nil {
		return path, originalName, noop
	}
	tmpPath := tmp.Name()
	if _, err := tmp.Write(buf.Bytes()); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
		return path, originalName, noop
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return path, originalName, noop
	}
	base := strings.TrimSuffix(originalName, filepath.Ext(originalName))
	if base == "" {
		base = "image"
	}
	return tmpPath, base + ".webp", func() { _ = os.Remove(tmpPath) }
}

func fitsWithinSide(w, h, maxSide int) bool {
	return maxSide <= 0 || (w <= maxSide && h <= maxSide)
}

func resizeToFit(img image.Image, maxSide int) image.Image {
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	if w <= 0 || h <= 0 || fitsWithinSide(w, h, maxSide) {
		return img
	}
	scale := float64(maxSide) / float64(max(w, h))
	nw := max(1, int(math.Round(float64(w)*scale)))
	nh := max(1, int(math.Round(float64(h)*scale)))
	dst := image.NewRGBA(image.Rect(0, 0, nw, nh))
	xdraw.CatmullRom.Scale(dst, dst.Bounds(), img, b, draw.Src, nil)
	return dst
}

// EXIF Orientation（TIFF tag 0x0112）的取值含义：描述「存储的像素」要如何变换
// 才是用户肉眼看到的方向。手机竖拍照片几乎都是 6 或 8。
const (
	exifOrientTopLeft     = 1 // 正常
	exifOrientTopRight    = 2 // 水平镜像
	exifOrientBottomRight = 3 // 旋转 180
	exifOrientBottomLeft  = 4 // 垂直镜像
	exifOrientLeftTop     = 5 // 转置
	exifOrientRightTop    = 6 // 顺时针 90
	exifOrientRightBottom = 7 // 反转置
	exifOrientLeftBottom  = 8 // 顺时针 270
)

// jpegOrientation 解析 JPEG 的 EXIF Orientation，返回 1~8。
// 未找到 Orientation、格式异常或非 JPEG 时返回 1（identity）。
func jpegOrientation(data []byte) int {
	if len(data) < 4 || data[0] != 0xFF || data[1] != 0xD8 || data[2] != 0xFF {
		return exifOrientTopLeft
	}
	for i := 2; i+4 <= len(data); {
		if data[i] != 0xFF {
			return exifOrientTopLeft
		}
		marker := data[i+1]
		if marker == 0xFF || marker == 0x01 || (marker >= 0xD0 && marker <= 0xD9) {
			i += 2
			continue
		}
		segLen := int(binary.BigEndian.Uint16(data[i+2 : i+4]))
		if segLen < 2 || i+2+segLen > len(data) {
			return exifOrientTopLeft
		}
		if marker == 0xE1 && segLen >= 10 {
			payload := data[i+4 : i+2+segLen]
			if len(payload) >= 6 && string(payload[:6]) == "Exif\x00\x00" {
				if o := tiffOrientation(payload[6:]); o != 0 {
					return o
				}
			}
		}
		if marker == 0xDA {
			return exifOrientTopLeft
		}
		i += 2 + segLen
	}
	return exifOrientTopLeft
}

func tiffOrientation(tiff []byte) int {
	if len(tiff) < 8 {
		return 0
	}
	var bo binary.ByteOrder
	switch {
	case tiff[0] == 'I' && tiff[1] == 'I':
		bo = binary.LittleEndian
	case tiff[0] == 'M' && tiff[1] == 'M':
		bo = binary.BigEndian
	default:
		return 0
	}
	if bo.Uint16(tiff[2:4]) != 42 {
		return 0
	}
	ifd := int(bo.Uint32(tiff[4:8]))
	if ifd < 8 || ifd+2 > len(tiff) {
		return 0
	}
	entries := int(bo.Uint16(tiff[ifd : ifd+2]))
	pos := ifd + 2
	for i := 0; i < entries; i++ {
		if pos+12 > len(tiff) {
			return 0
		}
		if bo.Uint16(tiff[pos:pos+2]) == 0x0112 &&
			bo.Uint16(tiff[pos+2:pos+4]) == 3 &&
			bo.Uint32(tiff[pos+4:pos+8]) == 1 {
			v := int(bo.Uint16(tiff[pos+8 : pos+10]))
			if v >= exifOrientTopLeft && v <= exifOrientLeftBottom {
				return v
			}
			return 0
		}
		pos += 12
	}
	return 0
}

func orientationSwapsDimensions(orientation int) bool {
	switch orientation {
	case exifOrientLeftTop, exifOrientRightTop, exifOrientRightBottom, exifOrientLeftBottom:
		return true
	}
	return false
}

type orientedImage struct {
	src        image.Image
	sx0, sy0   int
	w, h       int
	dstW, dstH int
	ori        int
}

func (o *orientedImage) ColorModel() color.Model { return o.src.ColorModel() }

func (o *orientedImage) Bounds() image.Rectangle { return image.Rect(0, 0, o.dstW, o.dstH) }

func (o *orientedImage) At(x, y int) color.Color {
	sx, sy := 0, 0
	switch o.ori {
	case exifOrientTopRight:
		sx, sy = o.w-1-x, y
	case exifOrientBottomRight:
		sx, sy = o.w-1-x, o.h-1-y
	case exifOrientBottomLeft:
		sx, sy = x, o.h-1-y
	case exifOrientLeftTop:
		sx, sy = y, x
	case exifOrientRightTop:
		sx, sy = y, o.h-1-x
	case exifOrientRightBottom:
		sx, sy = o.w-1-y, o.h-1-x
	case exifOrientLeftBottom:
		sx, sy = o.w-1-y, x
	default:
		sx, sy = x, y
	}
	return o.src.At(o.sx0+sx, o.sy0+sy)
}

func applyJPEGOrientation(img image.Image, orientation int) image.Image {
	if orientation <= exifOrientTopLeft || orientation > exifOrientLeftBottom {
		return img
	}
	b := img.Bounds()
	sw, sh := b.Dx(), b.Dy()
	if sw == 0 || sh == 0 {
		return img
	}
	dstW, dstH := sw, sh
	if orientationSwapsDimensions(orientation) {
		dstW, dstH = sh, sw
	}
	dst := image.NewRGBA(image.Rect(0, 0, dstW, dstH))
	draw.Draw(dst, dst.Bounds(), &orientedImage{
		src: img, sx0: b.Min.X, sy0: b.Min.Y,
		w: sw, h: sh, dstW: dstW, dstH: dstH,
		ori: orientation,
	}, image.Point{}, draw.Src)
	return dst
}
