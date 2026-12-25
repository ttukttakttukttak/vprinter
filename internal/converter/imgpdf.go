package converter

import (
	"bytes"
	"fmt"
	"image/jpeg"
	"os"
)

// BuildImagePDF packages one or more JPEG image files into a single valid PDF 1.4 document.
// Each JPEG is embedded directly with /DCTDecode (zero recompression) and sized using dpi.
func BuildImagePDF(jpegPaths []string, dpi int, outPath string) error {
	if len(jpegPaths) == 0 {
		return fmt.Errorf("no images to package into PDF")
	}
	if dpi <= 0 {
		dpi = 200
	}

	type pageImg struct {
		data   []byte
		width  int
		height int
	}

	pages := make([]pageImg, 0, len(jpegPaths))
	for _, p := range jpegPaths {
		raw, err := os.ReadFile(p)
		if err != nil {
			return fmt.Errorf("read jpeg %s: %w", p, err)
		}
		cfg, err := jpeg.DecodeConfig(bytes.NewReader(raw))
		if err != nil {
			return fmt.Errorf("decode jpeg header %s: %w", p, err)
		}
		pages = append(pages, pageImg{
			data:   raw,
			width:  cfg.Width,
			height: cfg.Height,
		})
	}

	// Object numbering:
	// 1: Catalog
	// 2: Pages
	// For page i (0-based):
	//   3 + i*3     : Page object
	//   3 + i*3 + 1 : Image XObject
	//   3 + i*3 + 2 : Content stream
	var buf bytes.Buffer
	buf.WriteString("%PDF-1.4\n%\xff\xff\xff\xff\n")

	totalObjs := 2 + len(pages)*3
	offsets := make([]int, totalObjs+1)

	writeObj := func(id int, body []byte) {
		offsets[id] = buf.Len()
		fmt.Fprintf(&buf, "%d 0 obj\n", id)
		buf.Write(body)
		buf.WriteString("\nendobj\n")
	}

	// 1: Catalog
	writeObj(1, []byte("<< /Type /Catalog /Pages 2 0 R >>"))

	// 2: Pages
	var kids bytes.Buffer
	kids.WriteString("<< /Type /Pages /Kids [")
	for i := range pages {
		fmt.Fprintf(&kids, " %d 0 R", 3+i*3)
	}
	fmt.Fprintf(&kids, " ] /Count %d >>", len(pages))
	writeObj(2, kids.Bytes())

	// Pages + Images + Content streams
	for i, pg := range pages {
		pageID := 3 + i*3
		imgID := pageID + 1
		contentID := pageID + 2

		wPt := float64(pg.width) * 72.0 / float64(dpi)
		hPt := float64(pg.height) * 72.0 / float64(dpi)

		pageDict := fmt.Sprintf(
			"<< /Type /Page /Parent 2 0 R /MediaBox [0 0 %.2f %.2f] /Resources << /XObject << /Im0 %d 0 R >> >> /Contents %d 0 R >>",
			wPt, hPt, imgID, contentID,
		)
		writeObj(pageID, []byte(pageDict))

		// Image XObject
		var imgObj bytes.Buffer
		fmt.Fprintf(&imgObj,
			"<< /Type /XObject /Subtype /Image /Width %d /Height %d /ColorSpace /DeviceRGB /BitsPerComponent 8 /Filter /DCTDecode /Length %d >>\nstream\n",
			pg.width, pg.height, len(pg.data),
		)
		imgObj.Write(pg.data)
		imgObj.WriteString("\nendstream")
		writeObj(imgID, imgObj.Bytes())

		// Content stream drawing /Im0 full-bleed
		stream := fmt.Sprintf("q %.2f 0 0 %.2f 0 0 cm /Im0 Do Q\n", wPt, hPt)
		contentObj := fmt.Sprintf("<< /Length %d >>\nstream\n%sendstream", len(stream), stream)
		writeObj(contentID, []byte(contentObj))
	}

	xrefPos := buf.Len()
	fmt.Fprintf(&buf, "xref\n0 %d\n", totalObjs+1)
	buf.WriteString("0000000000 65535 f \n")
	for id := 1; id <= totalObjs; id++ {
		fmt.Fprintf(&buf, "%010d 00000 n \n", offsets[id])
	}
	fmt.Fprintf(&buf, "trailer\n<< /Size %d /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n", totalObjs+1, xrefPos)

	return os.WriteFile(outPath, buf.Bytes(), 0o644)
}
