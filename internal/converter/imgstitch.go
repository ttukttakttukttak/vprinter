package converter

import (
	"archive/zip"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/jpeg"
	"image/png"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"vprinter/internal/config"
)

// MergeImagesVertical decodes multiple page images (JPEG/PNG) and stitches them top-to-bottom
// into a single tall image file with a subtle 2px page separator line.
func MergeImagesVertical(imgPaths []string, outPath string, format config.OutputFormat, jpegQuality int) error {
	if len(imgPaths) == 0 {
		return fmt.Errorf("병합할 이미지가 없습니다")
	}
	if jpegQuality <= 0 || jpegQuality > 100 {
		jpegQuality = 92
	}

	const sepHeight = 2
	decoded := make([]image.Image, 0, len(imgPaths))
	maxWidth := 0
	totalHeight := 0

	for i, p := range imgPaths {
		f, err := os.Open(p)
		if err != nil {
			return fmt.Errorf("open page image %s: %w", p, err)
		}
		img, _, err := image.Decode(f)
		_ = f.Close()
		if err != nil {
			return fmt.Errorf("decode page image %s: %w", p, err)
		}
		b := img.Bounds()
		if b.Dx() > maxWidth {
			maxWidth = b.Dx()
		}
		totalHeight += b.Dy()
		if i > 0 {
			totalHeight += sepHeight
		}
		decoded = append(decoded, img)
	}

	if maxWidth <= 0 || totalHeight <= 0 {
		return fmt.Errorf("유효하지 않은 이미지 크기입니다")
	}
	// Safety guard against huge bitmaps (> 65000px height in JPEG or > 250M total pixels).
	if format == config.FormatJPG && totalHeight > 65000 {
		return fmt.Errorf("세로 병합 높이가 JPEG 최대 한도(65,000px)를 초과합니다 (%dpx). PNG 또는 개별 페이지 모드를 사용하세요", totalHeight)
	}
	const maxTotalPixels int64 = 250_000_000
	if int64(maxWidth)*int64(totalHeight) > maxTotalPixels {
		return fmt.Errorf("세로 병합 이미지 총 픽셀 수(%dx%d)가 안전 한도를 초과합니다. 해상도(DPI)를 낮추거나 개별 페이지 모드를 사용하세요", maxWidth, totalHeight)
	}

	canvas := image.NewRGBA(image.Rect(0, 0, maxWidth, totalHeight))
	// White paper background
	draw.Draw(canvas, canvas.Bounds(), &image.Uniform{C: color.RGBA{R: 255, G: 255, B: 255, A: 255}}, image.Point{}, draw.Src)

	sepBrush := &image.Uniform{C: color.RGBA{R: 215, G: 220, B: 228, A: 255}}
	y := 0
	for i, img := range decoded {
		if i > 0 {
			draw.Draw(canvas, image.Rect(0, y, maxWidth, y+sepHeight), sepBrush, image.Point{}, draw.Src)
			y += sepHeight
		}
		b := img.Bounds()
		xOffset := (maxWidth - b.Dx()) / 2
		dstRect := image.Rect(xOffset, y, xOffset+b.Dx(), y+b.Dy())
		draw.Draw(canvas, dstRect, img, b.Min, draw.Src)
		y += b.Dy()
	}

	out, err := os.Create(outPath)
	if err != nil {
		return err
	}
	defer out.Close()

	ext := strings.ToLower(filepath.Ext(outPath))
	if format == config.FormatPNG || ext == ".png" {
		return png.Encode(out, canvas)
	}
	return jpeg.Encode(out, canvas, &jpeg.Options{Quality: jpegQuality})
}

// BundleImagesZip packages multiple rendered page images into a single .zip archive.
func BundleImagesZip(imgPaths []string, baseName, ext, zipPath string) error {
	if !strings.HasPrefix(ext, ".") {
		ext = "." + ext
	}
	zf, err := os.Create(zipPath)
	if err != nil {
		return err
	}
	defer zf.Close()

	zw := zip.NewWriter(zf)
	for i, src := range imgPaths {
		entryName := fmt.Sprintf("%s_p%03d%s", baseName, i+1, ext)
		w, err := zw.Create(entryName)
		if err != nil {
			_ = zw.Close()
			return err
		}
		in, err := os.Open(src)
		if err != nil {
			_ = zw.Close()
			return err
		}
		_, copyErr := io.Copy(w, in)
		_ = in.Close()
		if copyErr != nil {
			_ = zw.Close()
			return copyErr
		}
	}
	return zw.Close()
}

var (
	rePageObj   = regexp.MustCompile(`/Type\s*/Page\b`)
	rePagesNode = regexp.MustCompile(`/Type\s*/Pages\b[^>]*?/Count\s+(\d+)`)
)

// CountPDFPages estimates the number of pages in a PDF file without spawning a subprocess.
func CountPDFPages(pdfPath string) int {
	b, err := os.ReadFile(pdfPath)
	if err != nil || len(b) == 0 {
		return 0
	}
	matches := rePageObj.FindAllIndex(b, -1)
	if len(matches) > 0 {
		count := 0
		for _, loc := range matches {
			end := loc[1]
			// Exclude "/Type /Pages"
			if end < len(b) && (b[end] == 's' || b[end] == 'S') {
				continue
			}
			count++
		}
		if count > 0 {
			return count
		}
	}
	if m := rePagesNode.FindSubmatch(b); len(m) == 2 {
		if n, err := strconv.Atoi(string(m[1])); err == nil && n > 0 {
			return n
		}
	}
	return 1
}
