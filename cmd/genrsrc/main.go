package main

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"math"
	"os"
	"path/filepath"
)

const appManifestXML = `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<assembly xmlns="urn:schemas-microsoft-com:asm.v1" manifestVersion="1.0" xmlns:asmv3="urn:schemas-microsoft-com:asm.v3">
  <assemblyIdentity version="1.2.0.0" processorArchitecture="amd64" name="VPrinter.Desktop" type="win32"/>
  <description>VPrinter Software IP Printer and PDF/JPG Converter</description>
  <dependency>
    <dependentAssembly>
      <assemblyIdentity type="win32" name="Microsoft.Windows.Common-Controls" version="6.0.0.0" processorArchitecture="amd64" publicKeyToken="6595b64144ccf1df" language="*"/>
    </dependentAssembly>
  </dependency>
  <trustInfo xmlns="urn:schemas-microsoft-com:asm.v3">
    <security>
      <requestedPrivileges>
        <requestedExecutionLevel level="asInvoker" uiAccess="false"/>
      </requestedPrivileges>
    </security>
  </trustInfo>
  <asmv3:application>
    <asmv3:windowsSettings>
      <dpiAware xmlns="http://schemas.microsoft.com/SMI/2005/WindowsSettings">true/pm</dpiAware>
      <dpiAwareness xmlns="http://schemas.microsoft.com/SMI/2016/WindowsSettings">PerMonitorV2, PerMonitor</dpiAwareness>
    </asmv3:windowsSettings>
  </asmv3:application>
</assembly>`

type iconVariant struct {
	size    int
	resData []byte // DIB for <=64, PNG for >=128
}

func main() {
	sizes := []int{16, 24, 32, 48, 64, 128, 256}

	variants := make([]iconVariant, 0, len(sizes))
	var png256 []byte

	for _, sz := range sizes {
		img := renderSupersampledPrinterIcon(sz)
		if sz == 256 {
			var b bytes.Buffer
			if err := png.Encode(&b, img); err != nil {
				panic(err)
			}
			png256 = b.Bytes()
		}
		var payload []byte
		if sz >= 128 {
			var b bytes.Buffer
			if err := png.Encode(&b, img); err != nil {
				panic(err)
			}
			payload = b.Bytes()
		} else {
			payload = encodeIconDIB(img)
		}
		variants = append(variants, iconVariant{size: sz, resData: payload})
	}

	// 1. Write standalone vprinter.ico & internal/webui/favicon.ico & internal/webui/icon.png
	icoBytes := buildICOFile(variants)
	mustWrite("vprinter.ico", icoBytes)
	mustWrite(filepath.Join("internal", "webui", "favicon.ico"), icoBytes)
	mustWrite(filepath.Join("internal", "webui", "icon.png"), png256)

	// 2. Write cmd/vprinter/rsrc_windows_amd64.syso (RT_ICON + RT_GROUP_ICON + RT_MANIFEST)
	iconBlobs := make([][]byte, len(variants))
	for i, v := range variants {
		iconBlobs[i] = v.resData
	}
	grpBlob := buildGroupIconResource(variants)
	sysoBytes := buildAMD64COFFSyso(iconBlobs, grpBlob, []byte(appManifestXML))
	mustWrite(filepath.Join("cmd", "vprinter", "rsrc_windows_amd64.syso"), sysoBytes)

	fmt.Printf("Generated vprinter.ico (%d B), icon.png (%d B), rsrc_windows_amd64.syso (%d B)\n",
		len(icoBytes), len(png256), len(sysoBytes))
}

func mustWrite(path string, data []byte) {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		panic(err)
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		panic(err)
	}
}

// renderSupersampledPrinterIcon renders a crisp vector-math icon with 4x4 MSAA anti-aliasing.
func renderSupersampledPrinterIcon(size int) *image.NRGBA {
	const ss = 4
	img := image.NewNRGBA(image.Rect(0, 0, size, size))

	for py := 0; py < size; py++ {
		for px := 0; px < size; px++ {
			var rSum, gSum, bSum, aSum float64
			for sy := 0; sy < ss; sy++ {
				for sx := 0; sx < ss; sx++ {
					// Normalized [0, 1] coordinates
					u := (float64(px) + (float64(sx)+0.5)/ss) / float64(size)
					v := (float64(py) + (float64(sy)+0.5)/ss) / float64(size)
					cr, cg, cb, ca := sampleIconVector(u, v)
					alpha := float64(ca) / 255.0
					rSum += float64(cr) * alpha
					gSum += float64(cg) * alpha
					bSum += float64(cb) * alpha
					aSum += alpha
				}
			}
			samples := float64(ss * ss)
			avgA := aSum / samples
			if avgA <= 0.001 {
				img.SetNRGBA(px, py, color.NRGBA{0, 0, 0, 0})
				continue
			}
			img.SetNRGBA(px, py, color.NRGBA{
				R: clampByte((rSum / samples) / avgA),
				G: clampByte((gSum / samples) / avgA),
				B: clampByte((bSum / samples) / avgA),
				A: clampByte(avgA * 255.0),
			})
		}
	}
	return img
}

// sampleIconVector defines the crisp vector artwork in [0,1]x[0,1] space.
func sampleIconVector(u, v float64) (r, g, b, a uint8) {
	// 1. Outer rounded squircle badge [0.04, 0.96], corner radius 0.22
	if !inRoundedRect(u, v, 0.04, 0.04, 0.96, 0.96, 0.22) {
		return 0, 0, 0, 0
	}

	// Rich gradient background: top-left royal blue (#2563EB) -> bottom-right deep indigo/cyan (#0F3A8A)
	t := clamp01((u*0.55 + v*0.75))
	bgR := lerp(38, 17, t)
	bgG := lerp(112, 52, t)
	bgB := lerp(246, 166, t)

	// Subtle top gloss highlight
	if v < 0.45 && inRoundedRect(u, v, 0.07, 0.07, 0.93, 0.48, 0.18) {
		gloss := (0.45 - v) * 0.22
		bgR = lerp(bgR, 255, gloss)
		bgG = lerp(bgG, 255, gloss)
		bgB = lerp(bgB, 255, gloss)
	}

	outR, outG, outB := bgR, bgG, bgB

	// Drop shadow under printer & paper
	if inRoundedRect(u, v, 0.16, 0.36, 0.84, 0.72, 0.09) || inRoundedRect(u, v, 0.25, 0.56, 0.75, 0.90, 0.05) {
		outR *= 0.72
		outG *= 0.72
		outB *= 0.78
	}

	// 2. Top input paper sheet (clean bright white)
	if inRoundedRect(u, v, 0.26, 0.13, 0.74, 0.38, 0.04) {
		outR, outG, outB = 246, 250, 255
	}

	// 3. Printer main chassis (crisp white/silver rounded body)
	if inRoundedRect(u, v, 0.15, 0.33, 0.85, 0.68, 0.085) {
		shade := clamp01((v - 0.33) / 0.35)
		outR = lerp(255, 228, shade)
		outG = lerp(255, 235, shade)
		outB = lerp(255, 245, shade)

		// Dark slate printer slot/control bar
		if inRoundedRect(u, v, 0.21, 0.39, 0.79, 0.47, 0.03) {
			outR, outG, outB = 30, 41, 59
		}
		// Emerald green online status LED dot
		dx, dy := u-0.73, v-0.43
		if dx*dx+dy*dy <= 0.032*0.032 {
			outR, outG, outB = 34, 197, 94
		}
		// Output paper slot cavity
		if inRoundedRect(u, v, 0.22, 0.54, 0.78, 0.64, 0.025) {
			outR, outG, outB = 15, 23, 42
		}
	}

	// 4. Printed output document emerging at bottom with vibrant PDF (coral red) + JPG (sky blue) bars
	if inRoundedRect(u, v, 0.25, 0.56, 0.75, 0.88, 0.045) {
		outR, outG, outB = 255, 255, 255
		// Red PDF accent bar
		if inRoundedRect(u, v, 0.32, 0.63, 0.68, 0.69, 0.02) {
			outR, outG, outB = 239, 68, 68
		}
		// Sky-blue JPG accent bar
		if inRoundedRect(u, v, 0.32, 0.73, 0.60, 0.79, 0.02) {
			outR, outG, outB = 14, 165, 233
		}
	}

	return clampByte(outR), clampByte(outG), clampByte(outB), 255
}

func inRoundedRect(x, y, x0, y0, x1, y1, r float64) bool {
	if x < x0 || x > x1 || y < y0 || y > y1 {
		return false
	}
	cx := math.Max(x0+r, math.Min(x, x1-r))
	cy := math.Max(y0+r, math.Min(y, y1-r))
	dx, dy := x-cx, y-cy
	return dx*dx+dy*dy <= r*r
}

func lerp(a, b, t float64) float64 { return a + (b-a)*t }
func clamp01(v float64) float64    { return math.Max(0, math.Min(1, v)) }
func clampByte(v float64) uint8 {
	if v <= 0 {
		return 0
	}
	if v >= 255 {
		return 255
	}
	return uint8(math.Round(v))
}

// encodeIconDIB encodes an NRGBA image as a standard Win32 32-bit BGRA BITMAPINFOHEADER + XOR + AND mask.
func encodeIconDIB(img *image.NRGBA) []byte {
	w := img.Bounds().Dx()
	h := img.Bounds().Dy()
	andRowBytes := ((w + 31) / 32) * 4
	xorSize := w * h * 4
	andSize := andRowBytes * h

	var buf bytes.Buffer
	// BITMAPINFOHEADER (40 bytes), biHeight = h * 2 (includes XOR + AND mask)
	_ = binary.Write(&buf, binary.LittleEndian, uint32(40))
	_ = binary.Write(&buf, binary.LittleEndian, int32(w))
	_ = binary.Write(&buf, binary.LittleEndian, int32(h*2))
	_ = binary.Write(&buf, binary.LittleEndian, uint16(1))  // biPlanes
	_ = binary.Write(&buf, binary.LittleEndian, uint16(32)) // biBitCount
	_ = binary.Write(&buf, binary.LittleEndian, uint32(0))  // BI_RGB
	_ = binary.Write(&buf, binary.LittleEndian, uint32(xorSize+andSize))
	_ = binary.Write(&buf, binary.LittleEndian, int32(0))
	_ = binary.Write(&buf, binary.LittleEndian, int32(0))
	_ = binary.Write(&buf, binary.LittleEndian, uint32(0))
	_ = binary.Write(&buf, binary.LittleEndian, uint32(0))

	// Bottom-up 32-bit BGRA XOR bitmap
	for y := h - 1; y >= 0; y-- {
		for x := 0; x < w; x++ {
			c := img.NRGBAAt(x, y)
			buf.Write([]byte{c.B, c.G, c.R, c.A})
		}
	}

	// Bottom-up 1-bit AND mask (bit=1 where completely transparent)
	row := make([]byte, andRowBytes)
	for y := h - 1; y >= 0; y-- {
		for i := range row {
			row[i] = 0
		}
		for x := 0; x < w; x++ {
			if img.NRGBAAt(x, y).A == 0 {
				row[x/8] |= 0x80 >> (uint(x) % 8)
			}
		}
		buf.Write(row)
	}
	return buf.Bytes()
}

func buildICOFile(items []iconVariant) []byte {
	var buf bytes.Buffer
	_ = binary.Write(&buf, binary.LittleEndian, uint16(0))
	_ = binary.Write(&buf, binary.LittleEndian, uint16(1)) // ICON
	_ = binary.Write(&buf, binary.LittleEndian, uint16(len(items)))

	dataOffset := uint32(6 + len(items)*16)
	for _, v := range items {
		dim := uint8(v.size)
		if v.size >= 256 {
			dim = 0
		}
		buf.WriteByte(dim)
		buf.WriteByte(dim)
		buf.WriteByte(0)
		buf.WriteByte(0)
		_ = binary.Write(&buf, binary.LittleEndian, uint16(1))
		_ = binary.Write(&buf, binary.LittleEndian, uint16(32))
		_ = binary.Write(&buf, binary.LittleEndian, uint32(len(v.resData)))
		_ = binary.Write(&buf, binary.LittleEndian, dataOffset)
		dataOffset += uint32(len(v.resData))
	}
	for _, v := range items {
		buf.Write(v.resData)
	}
	return buf.Bytes()
}

func buildGroupIconResource(items []iconVariant) []byte {
	var buf bytes.Buffer
	_ = binary.Write(&buf, binary.LittleEndian, uint16(0))
	_ = binary.Write(&buf, binary.LittleEndian, uint16(1))
	_ = binary.Write(&buf, binary.LittleEndian, uint16(len(items)))
	for i, v := range items {
		dim := uint8(v.size)
		if v.size >= 256 {
			dim = 0
		}
		// GRPICONDIRENTRY (14 bytes)
		buf.WriteByte(dim)
		buf.WriteByte(dim)
		buf.WriteByte(0)
		buf.WriteByte(0)
		_ = binary.Write(&buf, binary.LittleEndian, uint16(1))
		_ = binary.Write(&buf, binary.LittleEndian, uint16(32))
		_ = binary.Write(&buf, binary.LittleEndian, uint32(len(v.resData)))
		_ = binary.Write(&buf, binary.LittleEndian, uint16(i+1)) // nID (1-based RT_ICON ID)
	}
	return buf.Bytes()
}

// buildAMD64COFFSyso builds a valid Windows x64 COFF object (.syso) with .rsrc containing
// RT_ICON (3), RT_GROUP_ICON (14), and RT_MANIFEST (24).
func buildAMD64COFFSyso(iconBlobs [][]byte, grpIconBlob []byte, manifestBlob []byte) []byte {
	// Resource types:
	//   3  = RT_ICON       (N IDs: 1..N)
	//   14 = RT_GROUP_ICON (1 ID : 1)
	//   24 = RT_MANIFEST   (1 ID : 1)
	numIcons := len(iconBlobs)
	totalLeaves := numIcons + 2 // N icons + 1 group_icon + 1 manifest

	// Directory sizes:
	// Root dir: 16 + 3*8 = 40 bytes
	// Type 3 (RT_ICON) L2 dir: 16 + numIcons*8
	// Type 14 (RT_GROUP_ICON) L2 dir: 16 + 1*8 = 24
	// Type 24 (RT_MANIFEST) L2 dir: 16 + 1*8 = 24
	// Language L3 dirs: totalLeaves * (16 + 1*8) = totalLeaves * 24
	// Data entries: totalLeaves * 16
	rootOff := uint32(0)
	l2IconOff := rootOff + 40
	l2GrpOff := l2IconOff + uint32(16+numIcons*8)
	l2ManOff := l2GrpOff + 24
	l3StartOff := l2ManOff + 24
	dataEntryStartOff := l3StartOff + uint32(totalLeaves*24)
	blobsStartOff := align8(dataEntryStartOff + uint32(totalLeaves*16))

	var sec bytes.Buffer
	writeDirHeader := func(idCount uint16) {
		_ = binary.Write(&sec, binary.LittleEndian, uint32(0)) // Characteristics
		_ = binary.Write(&sec, binary.LittleEndian, uint32(0)) // TimeDateStamp
		_ = binary.Write(&sec, binary.LittleEndian, uint16(0)) // MajorVersion
		_ = binary.Write(&sec, binary.LittleEndian, uint16(0)) // MinorVersion
		_ = binary.Write(&sec, binary.LittleEndian, uint16(0)) // NumberOfNamedEntries
		_ = binary.Write(&sec, binary.LittleEndian, idCount)   // NumberOfIdEntries
	}
	writeDirEntry := func(id uint32, targetOff uint32, isSubdir bool) {
		_ = binary.Write(&sec, binary.LittleEndian, id)
		if isSubdir {
			targetOff |= 0x80000000
		}
		_ = binary.Write(&sec, binary.LittleEndian, targetOff)
	}

	// Level 1: Root Directory
	writeDirHeader(3)
	writeDirEntry(3, l2IconOff, true)
	writeDirEntry(14, l2GrpOff, true)
	writeDirEntry(24, l2ManOff, true)

	// Level 2: RT_ICON (IDs 1..numIcons -> L3 indices 0..numIcons-1)
	writeDirHeader(uint16(numIcons))
	for i := 0; i < numIcons; i++ {
		writeDirEntry(uint32(i+1), l3StartOff+uint32(i*24), true)
	}
	// Level 2: RT_GROUP_ICON (ID 1 -> L3 index numIcons)
	writeDirHeader(1)
	writeDirEntry(1, l3StartOff+uint32(numIcons*24), true)
	// Level 2: RT_MANIFEST (ID 1 -> L3 index numIcons+1)
	writeDirHeader(1)
	writeDirEntry(1, l3StartOff+uint32((numIcons+1)*24), true)

	// Level 3: Language Directories (0x0409 -> DataEntry index 0..totalLeaves-1)
	for i := 0; i < totalLeaves; i++ {
		writeDirHeader(1)
		writeDirEntry(0x0409, dataEntryStartOff+uint32(i*16), false)
	}

	// Prepare raw blobs and compute exact offsets
	allBlobs := make([][]byte, 0, totalLeaves)
	allBlobs = append(allBlobs, iconBlobs...)
	allBlobs = append(allBlobs, grpIconBlob, manifestBlob)

	blobOffsets := make([]uint32, totalLeaves)
	curBlobOff := blobsStartOff
	for i, b := range allBlobs {
		blobOffsets[i] = curBlobOff
		curBlobOff = align8(curBlobOff + uint32(len(b)))
	}

	// Data Entries + track RVA relocation offsets
	relocAddrs := make([]uint32, totalLeaves)
	for i, b := range allBlobs {
		relocAddrs[i] = uint32(sec.Len()) // OffsetToData field inside .rsrc
		_ = binary.Write(&sec, binary.LittleEndian, blobOffsets[i])
		_ = binary.Write(&sec, binary.LittleEndian, uint32(len(b)))
		_ = binary.Write(&sec, binary.LittleEndian, uint32(0)) // CodePage
		_ = binary.Write(&sec, binary.LittleEndian, uint32(0)) // Reserved
	}

	// Pad up to blobsStartOff and write blobs
	for uint32(sec.Len()) < blobsStartOff {
		sec.WriteByte(0)
	}
	for i, b := range allBlobs {
		if uint32(sec.Len()) != blobOffsets[i] {
			panic("blob offset mismatch")
		}
		sec.Write(b)
		nextAligned := align8(uint32(sec.Len()))
		for uint32(sec.Len()) < nextAligned {
			sec.WriteByte(0)
		}
	}

	rawSec := sec.Bytes()
	rawPtr := uint32(20 + 40)
	relocPtr := rawPtr + uint32(len(rawSec))
	symPtr := relocPtr + uint32(len(relocAddrs)*10)

	var coff bytes.Buffer
	// IMAGE_FILE_HEADER (20 bytes)
	_ = binary.Write(&coff, binary.LittleEndian, uint16(0x8664)) // AMD64
	_ = binary.Write(&coff, binary.LittleEndian, uint16(1))      // 1 section
	_ = binary.Write(&coff, binary.LittleEndian, uint32(0))      // TimeDateStamp
	_ = binary.Write(&coff, binary.LittleEndian, symPtr)         // PointerToSymbolTable
	_ = binary.Write(&coff, binary.LittleEndian, uint32(1))      // NumberOfSymbols
	_ = binary.Write(&coff, binary.LittleEndian, uint16(0))      // SizeOfOptionalHeader
	_ = binary.Write(&coff, binary.LittleEndian, uint16(0))      // Characteristics

	// IMAGE_SECTION_HEADER (40 bytes)
	coff.Write([]byte{'.', 'r', 's', 'r', 'c', 0, 0, 0})
	_ = binary.Write(&coff, binary.LittleEndian, uint32(0)) // VirtualSize
	_ = binary.Write(&coff, binary.LittleEndian, uint32(0)) // VirtualAddress
	_ = binary.Write(&coff, binary.LittleEndian, uint32(len(rawSec)))
	_ = binary.Write(&coff, binary.LittleEndian, rawPtr)
	_ = binary.Write(&coff, binary.LittleEndian, relocPtr)
	_ = binary.Write(&coff, binary.LittleEndian, uint32(0)) // PointerToLinenumbers
	_ = binary.Write(&coff, binary.LittleEndian, uint16(len(relocAddrs)))
	_ = binary.Write(&coff, binary.LittleEndian, uint16(0))          // NumberOfLinenumbers
	_ = binary.Write(&coff, binary.LittleEndian, uint32(0x40000040)) // CNT_INITIALIZED_DATA | MEM_READ

	// Section Data
	coff.Write(rawSec)

	// COFF Relocations (10 bytes each: VirtualAddress, SymbolTableIndex=0, Type=IMAGE_REL_AMD64_ADDR32NB=0x0003)
	for _, rvaFieldOff := range relocAddrs {
		_ = binary.Write(&coff, binary.LittleEndian, rvaFieldOff)
		_ = binary.Write(&coff, binary.LittleEndian, uint32(0))
		_ = binary.Write(&coff, binary.LittleEndian, uint16(0x0003))
	}

	// COFF Symbol Table (1 symbol, 18 bytes: ".rsrc", Value=0, Section=1, Type=0, StorageClass=STATIC(3), Aux=0)
	coff.Write([]byte{'.', 'r', 's', 'r', 'c', 0, 0, 0})
	_ = binary.Write(&coff, binary.LittleEndian, uint32(0))
	_ = binary.Write(&coff, binary.LittleEndian, int16(1))
	_ = binary.Write(&coff, binary.LittleEndian, uint16(0))
	coff.WriteByte(3)
	coff.WriteByte(0)

	// Empty COFF String Table (4 bytes = size 4)
	_ = binary.Write(&coff, binary.LittleEndian, uint32(4))

	return coff.Bytes()
}

func align8(n uint32) uint32 {
	return (n + 7) &^ 7
}
