package converter

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"vprinter/internal/config"
	"vprinter/internal/pjl"
)

// Engine wraps Ghostscript and GhostPCL command-line conversion workflows.
type Engine struct {
	GSPath   string
	GPCLPath string
}

// ToolStatus reports detected conversion binary paths.
type ToolStatus struct {
	GhostscriptPath string `json:"ghostscript_path"`
	GhostscriptOK   bool   `json:"ghostscript_ok"`
	GhostPCLPath    string `json:"ghostpcl_path"`
	GhostPCLOK      bool   `json:"ghostpcl_ok"`
}

// DetectTools searches explicit paths, bundled app subfolders, PATH, and standard Windows Ghostscript install directories.
func DetectTools(preferredGS, preferredGPCL string) ToolStatus {
	gs := resolveExe(preferredGS, []string{"gswin64c.exe", "gswin32c.exe", "gs"}, "gswin*c.exe")
	gpcl := resolveExe(preferredGPCL, []string{"gpcl6win64.exe", "gpcl6win32.exe", "gpcl6"}, "gpcl6*.exe")
	return ToolStatus{
		GhostscriptPath: gs,
		GhostscriptOK:   gs != "",
		GhostPCLPath:    gpcl,
		GhostPCLOK:      gpcl != "",
	}
}

func resolveExe(preferred string, names []string, globPattern string) string {
	if preferred != "" {
		if st, err := os.Stat(preferred); err == nil && !st.IsDir() {
			return preferred
		}
	}
	// Check portable directories alongside executable first.
	if exe, err := os.Executable(); err == nil {
		exeDir := filepath.Dir(exe)
		for _, sub := range []string{"", "bin", filepath.Join("gs", "bin"), "ghostscript"} {
			for _, n := range names {
				cand := filepath.Join(exeDir, sub, n)
				if st, err := os.Stat(cand); err == nil && !st.IsDir() {
					return cand
				}
			}
		}
	}
	for _, n := range names {
		if p, err := exec.LookPath(n); err == nil {
			return p
		}
	}
	roots := []string{
		`C:\Program Files\gs`,
		`C:\Program Files (x86)\gs`,
		`C:\Program Files\GhostPDL`,
		`C:\Program Files (x86)\GhostPDL`,
	}
	var candidates []string
	for _, root := range roots {
		entries, err := os.ReadDir(root)
		if err != nil {
			continue
		}
		for _, e := range entries {
			if !e.IsDir() {
				continue
			}
			binDir := filepath.Join(root, e.Name(), "bin")
			matches, _ := filepath.Glob(filepath.Join(binDir, globPattern))
			candidates = append(candidates, matches...)
		}
	}
	if len(candidates) > 0 {
		sort.Strings(candidates)
		return candidates[len(candidates)-1]
	}
	return ""
}

// New creates an Engine using configured or auto-detected binaries.
func New(preferredGS, preferredGPCL string) *Engine {
	st := DetectTools(preferredGS, preferredGPCL)
	return &Engine{
		GSPath:   st.GhostscriptPath,
		GPCLPath: st.GhostPCLPath,
	}
}

// StreamToPDF converts a raw spool file (PostScript, PCL5, PCL-XL, or PDF) to an intermediate PDF.
func (e *Engine) StreamToPDF(ctx context.Context, lang pjl.Language, inputPath, outPDF string, dpi int) error {
	return e.StreamToPDFWithOptions(ctx, lang, inputPath, outPDF, dpi, true)
}

// StreamToPDFWithOptions converts a raw spool file to PDF, optionally stripping Title and Author metadata.
func (e *Engine) StreamToPDFWithOptions(ctx context.Context, lang pjl.Language, inputPath, outPDF string, dpi int, stripTitleAuthor bool) error {
	if dpi <= 0 {
		dpi = 600
	}
	switch lang {
	case pjl.LangPDF:
		if stripTitleAuthor && e.GSPath != "" {
			return e.StripPDFTitleAuthor(ctx, inputPath, outPDF)
		}
		return copyFile(inputPath, outPDF)
	case pjl.LangPostScript:
		if e.GSPath == "" {
			return errors.New("Ghostscript(gswin64c.exe)가 설정되지 않았습니다")
		}
		args := []string{
			"-dSAFER",
			"-dNOPAUSE",
			"-dBATCH",
			"-dQUIET",
			"-sDEVICE=pdfwrite",
			"-dCompatibilityLevel=1.4",
			"-dPDFSETTINGS=/prepress",
			"-dEmbedAllFonts=true",
			"-dSubsetFonts=true",
			"-dAutoRotatePages=/None",
			"-dDownsampleColorImages=false",
			"-dDownsampleGrayImages=false",
			"-dDownsampleMonoImages=false",
			fmt.Sprintf("-r%d", dpi),
			"-sOutputFile=" + outPDF,
		}
		if stripTitleAuthor {
			args = append(args, "-dParseDSCCommentsForDocInfo=false")
		}
		args = append(args, "-f", inputPath)
		if stripTitleAuthor {
			args = append(args, "-c", "[ /Title () /Author () /DOCINFO pdfmark")
		}
		return runCmd(ctx, e.GSPath, args)
	case pjl.LangPCL5, pjl.LangPCLXL:
		if e.GPCLPath == "" {
			return errors.New("GhostPCL(gpcl6win64.exe)가 설치/설정되지 않아 PCL 문서를 변환할 수 없습니다")
		}
		// Windows PCL5/PCL-XL drivers typically emit 600 DPI soft-font bitmaps and ROP fills.
		// Using at least 600 DPI with font embedding and no downsampling avoids hollow/broken Korean glyphs.
		pclDPI := dpi
		if pclDPI < 600 {
			pclDPI = 600
		}
		rawOut := outPDF
		if stripTitleAuthor && e.GSPath != "" {
			rawOut = outPDF + ".raw.pdf"
			defer os.Remove(rawOut)
		}
		args := []string{
			"-dSAFER",
			"-dNOPAUSE",
			"-dBATCH",
			"-dQUIET",
			"-sDEVICE=pdfwrite",
			"-dCompatibilityLevel=1.4",
			"-dPDFSETTINGS=/prepress",
			"-dEmbedAllFonts=true",
			"-dSubsetFonts=true",
			"-dAutoRotatePages=/None",
			"-dDownsampleColorImages=false",
			"-dDownsampleGrayImages=false",
			"-dDownsampleMonoImages=false",
			"-dUseFastColor=true",
			fmt.Sprintf("-r%d", pclDPI),
			"-sOutputFile=" + rawOut,
			inputPath,
		}
		if err := runCmd(ctx, e.GPCLPath, args); err != nil {
			return err
		}
		if stripTitleAuthor && e.GSPath != "" {
			return e.StripPDFTitleAuthor(ctx, rawOut, outPDF)
		}
		return nil
	default:
		return fmt.Errorf("지원하지 않거나 판별할 수 없는 인쇄 언어입니다: %s", lang)
	}
}

// StripPDFTitleAuthor removes Title and Author metadata from a PDF using Ghostscript pdfwrite.
func (e *Engine) StripPDFTitleAuthor(ctx context.Context, inPDF, outPDF string) error {
	if e.GSPath == "" {
		return copyFile(inPDF, outPDF)
	}
	args := []string{
		"-dSAFER", "-dNOPAUSE", "-dBATCH", "-dQUIET",
		"-sDEVICE=pdfwrite",
		"-dCompatibilityLevel=1.4",
		"-dAutoRotatePages=/None",
		"-dParseDSCCommentsForDocInfo=false",
		"-sOutputFile=" + outPDF,
		"-f", inPDF,
		"-c", "[ /Title () /Author () /DOCINFO pdfmark",
	}
	return runCmd(ctx, e.GSPath, args)
}

// MergePDFs concatenates multiple PDF files into one output PDF using Ghostscript.
func (e *Engine) MergePDFs(ctx context.Context, inputs []string, outPDF string) error {
	return e.MergePDFsWithOptions(ctx, inputs, outPDF, true)
}

// MergePDFsWithOptions concatenates multiple PDF files, optionally clearing Title and Author metadata.
func (e *Engine) MergePDFsWithOptions(ctx context.Context, inputs []string, outPDF string, stripTitleAuthor bool) error {
	if len(inputs) == 0 {
		return errors.New("병합할 PDF가 없습니다")
	}
	if len(inputs) == 1 {
		if stripTitleAuthor && e.GSPath != "" {
			return e.StripPDFTitleAuthor(ctx, inputs[0], outPDF)
		}
		return copyFile(inputs[0], outPDF)
	}
	if e.GSPath == "" {
		return errors.New("PDF 병합에는 Ghostscript가 필요합니다")
	}
	args := []string{
		"-dSAFER",
		"-dNOPAUSE",
		"-dBATCH",
		"-dQUIET",
		"-sDEVICE=pdfwrite",
		"-dAutoRotatePages=/None",
		"-sOutputFile=" + outPDF,
	}
	if stripTitleAuthor {
		args = append(args, "-dParseDSCCommentsForDocInfo=false")
	}
	args = append(args, "-f")
	args = append(args, inputs...)
	if stripTitleAuthor {
		args = append(args, "-c", "[ /Title () /Author () /DOCINFO pdfmark")
	}
	return runCmd(ctx, e.GSPath, args)
}

// OutputExt returns the canonical file extension (without dot) for a profile output format.
func OutputExt(format config.OutputFormat) string {
	switch format {
	case config.FormatPNG:
		return "png"
	case config.FormatJPG:
		return "jpg"
	case config.FormatBMP:
		return "bmp"
	case config.FormatTIFF:
		return "tif"
	default:
		return "pdf"
	}
}

type renderOpts struct {
	dpi         int
	jpegQuality int
	antiAlias   bool
}

// FinalizeOutput applies rotation, color conversion, encryption, and format export to a PDF and writes
// final files into saveDir using baseName. If exactPath is non-empty (e.g. chosen via Save As),
// single-file outputs are written directly to exactPath and multi-page images use exactPath's
// directory and stem.
func (e *Engine) FinalizeOutput(ctx context.Context, srcPDF string, prof config.Profile, saveDir, baseName string, exactPath ...string) ([]string, error) {
	chosenExact := ""
	if len(exactPath) > 0 {
		chosenExact = strings.TrimSpace(exactPath[0])
	}
	if chosenExact != "" {
		saveDir = filepath.Dir(chosenExact)
		baseName = strings.TrimSuffix(filepath.Base(chosenExact), filepath.Ext(chosenExact))
	}
	if err := os.MkdirAll(saveDir, 0o755); err != nil {
		return nil, fmt.Errorf("create save dir: %w", err)
	}

	tmpDir, err := os.MkdirTemp("", "vprinter_post_*")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(tmpDir)

	workPDF := srcPDF
	colorMode := prof.ColorMode
	if colorMode == "" {
		colorMode = "color"
	}
	jpegQ := prof.JPEGQuality
	if jpegQ <= 0 || jpegQ > 100 {
		jpegQ = 92
	}
	dpi := prof.DPI
	if dpi <= 0 {
		dpi = 300
	}

	// Step 1: Optional page rotation (90, 180, 270)
	if prof.PageRotate != 0 {
		rotPDF := filepath.Join(tmpDir, "rotated.pdf")
		if err := e.rotatePDF(ctx, workPDF, rotPDF, prof.PageRotate); err != nil {
			return nil, fmt.Errorf("page rotate failed: %w", err)
		}
		workPDF = rotPDF
	}

	resolveSingle := func(ext string) string {
		if chosenExact != "" {
			if !strings.HasSuffix(strings.ToLower(chosenExact), ext) {
				return chosenExact + ext
			}
			return chosenExact
		}
		return config.UniqueFilePath(saveDir, baseName, ext)
	}

	exportPDF := func(targetPDF string) error {
		src := workPDF
		if colorMode == "gray" && e.GSPath != "" {
			grayPDF := filepath.Join(tmpDir, "gray.pdf")
			if err := e.convertPDFGray(ctx, src, grayPDF); err != nil {
				return err
			}
			src = grayPDF
		} else if colorMode == "mono" && e.GSPath != "" {
			// Monochrome PDF via grayscale JPEG image-PDF fallback or tiff/pdfwrite
			jpegs, err := e.renderImages(ctx, src, tmpDir, "mono_pg", "jpeggray", ".jpg", renderOpts{dpi: dpi, jpegQuality: jpegQ, antiAlias: false})
			if err == nil {
				monoPDF := filepath.Join(tmpDir, "mono.pdf")
				if BuildImagePDF(jpegs, dpi, monoPDF) == nil {
					src = monoPDF
				}
			}
		}
		if strings.TrimSpace(prof.PDFPassword) != "" {
			return e.encryptPDF(ctx, src, targetPDF, prof.PDFPassword)
		}
		return copyFile(src, targetPDF)
	}

	exportRasterImages := func(imgFmt config.OutputFormat, forceAutoUnique bool) ([]string, error) {
		device, ext, aa := rasterDeviceAndExt(imgFmt, colorMode)
		imgs, err := e.renderImages(ctx, workPDF, tmpDir, "page", device, ext, renderOpts{
			dpi:         dpi,
			jpegQuality: jpegQ,
			antiAlias:   aa,
		})
		if err != nil {
			return nil, err
		}

		pageMode := prof.ImagePageMode
		if pageMode == "" {
			pageMode = "separate"
		}

		// Vertical stitched single image
		if len(imgs) > 1 && pageMode == "merge_vertical" && (imgFmt == config.FormatJPG || imgFmt == config.FormatPNG) {
			var finalPath string
			if !forceAutoUnique && chosenExact != "" {
				finalPath = resolveSingle(ext)
			} else {
				finalPath = config.UniqueFilePath(saveDir, baseName, ext)
			}
			if err := MergeImagesVertical(imgs, finalPath, imgFmt, jpegQ); err != nil {
				return nil, err
			}
			return []string{finalPath}, nil
		}

		// Multi-page ZIP bundle
		if len(imgs) > 1 && pageMode == "zip" {
			var finalZip string
			if !forceAutoUnique && chosenExact != "" {
				finalZip = resolveSingle(".zip")
			} else {
				finalZip = config.UniqueFilePath(saveDir, baseName, ".zip")
			}
			if err := BundleImagesZip(imgs, baseName, ext, finalZip); err != nil {
				return nil, err
			}
			return []string{finalZip}, nil
		}

		targetDir := saveDir
		if len(imgs) > 1 && pageMode == "subfolder" {
			targetDir = filepath.Join(saveDir, baseName)
			if err := os.MkdirAll(targetDir, 0o755); err != nil {
				return nil, err
			}
		}

		var outPaths []string
		for idx, tmpImg := range imgs {
			var finalPath string
			if len(imgs) == 1 && !forceAutoUnique && chosenExact != "" {
				finalPath = resolveSingle(ext)
			} else {
				stem := baseName
				if len(imgs) > 1 {
					stem = fmt.Sprintf("%s_p%03d", baseName, idx+1)
				}
				finalPath = config.UniqueFilePath(targetDir, stem, ext)
			}
			if err := copyFile(tmpImg, finalPath); err != nil {
				return nil, err
			}
			outPaths = append(outPaths, finalPath)
		}
		return outPaths, nil
	}

	// Step 2: Format-specific export
	switch prof.OutputFormat {
	case config.FormatPDF:
		finalPath := resolveSingle(".pdf")
		if err := exportPDF(finalPath); err != nil {
			return nil, err
		}
		return []string{finalPath}, nil

	case config.FormatPDFImage:
		dev := "jpeg"
		if colorMode == "gray" || colorMode == "mono" {
			dev = "jpeggray"
		}
		jpegs, err := e.renderImages(ctx, workPDF, tmpDir, "page", dev, ".jpg", renderOpts{
			dpi:         dpi,
			jpegQuality: jpegQ,
			antiAlias:   colorMode != "mono",
		})
		if err != nil {
			return nil, fmt.Errorf("rasterize for pdf_image: %w", err)
		}
		imgPDF := filepath.Join(tmpDir, "imgonly.pdf")
		if err := BuildImagePDF(jpegs, dpi, imgPDF); err != nil {
			return nil, fmt.Errorf("build image pdf: %w", err)
		}
		finalPath := resolveSingle(".pdf")
		if strings.TrimSpace(prof.PDFPassword) != "" {
			if err := e.encryptPDF(ctx, imgPDF, finalPath, prof.PDFPassword); err != nil {
				return nil, fmt.Errorf("encrypt image PDF failed: %w", err)
			}
		} else {
			if err := copyFile(imgPDF, finalPath); err != nil {
				return nil, err
			}
		}
		return []string{finalPath}, nil

	case config.FormatTIFF:
		if e.GSPath == "" {
			return nil, errors.New("TIFF 변환에는 Ghostscript가 필요합니다")
		}
		finalPath := resolveSingle(".tif")
		tiffDev := "tiff24nc"
		comp := "lzw"
		switch colorMode {
		case "gray":
			tiffDev = "tiffgray"
		case "mono":
			tiffDev = "tiffg4"
			comp = ""
		}
		args := []string{
			"-dSAFER", "-dNOPAUSE", "-dBATCH", "-dQUIET",
			"-sDEVICE=" + tiffDev,
		}
		if comp != "" {
			args = append(args, "-sCompression="+comp)
		}
		if colorMode != "mono" {
			args = append(args, "-dTextAlphaBits=4", "-dGraphicsAlphaBits=4")
		}
		args = append(args,
			fmt.Sprintf("-r%d", dpi),
			"-sOutputFile="+finalPath,
			"-f", workPDF,
		)
		if err := runCmd(ctx, e.GSPath, args); err != nil {
			return nil, err
		}
		return []string{finalPath}, nil

	case config.FormatPNG, config.FormatJPG, config.FormatBMP:
		return exportRasterImages(prof.OutputFormat, false)

	case config.FormatPDFAndJPG:
		pdfOut := resolveSingle(".pdf")
		if err := exportPDF(pdfOut); err != nil {
			return nil, err
		}
		jpgOuts, err := exportRasterImages(config.FormatJPG, true)
		if err != nil {
			return nil, err
		}
		return append([]string{pdfOut}, jpgOuts...), nil

	default:
		return nil, fmt.Errorf("지원하지 않는 출력 포맷: %s", prof.OutputFormat)
	}
}

func rasterDeviceAndExt(format config.OutputFormat, colorMode string) (device, ext string, antiAlias bool) {
	switch format {
	case config.FormatJPG:
		if colorMode == "gray" || colorMode == "mono" {
			return "jpeggray", ".jpg", colorMode != "mono"
		}
		return "jpeg", ".jpg", true
	case config.FormatBMP:
		switch colorMode {
		case "gray":
			return "bmpgray", ".bmp", true
		case "mono":
			return "bmpmono", ".bmp", false
		default:
			return "bmp16m", ".bmp", true
		}
	default: // PNG
		switch colorMode {
		case "gray":
			return "pnggray", ".png", true
		case "mono":
			return "pngmono", ".png", false
		default:
			return "png16m", ".png", true
		}
	}
}

// RenderPreviewJPEG renders a single 1-based page of pdfPath to JPEG bytes for live UI preview.
func (e *Engine) RenderPreviewJPEG(ctx context.Context, pdfPath string, pageNum, dpi int) ([]byte, error) {
	if e.GSPath == "" {
		return nil, errors.New("Ghostscript가 설치되어 있지 않아 미리보기를 생성할 수 없습니다")
	}
	if pageNum < 1 {
		pageNum = 1
	}
	if dpi < 72 || dpi > 300 {
		dpi = 140
	}
	tmpDir, err := os.MkdirTemp("", "vprinter_prev_*")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(tmpDir)

	outJPG := filepath.Join(tmpDir, "preview.jpg")
	args := []string{
		"-dSAFER", "-dNOPAUSE", "-dBATCH", "-dQUIET",
		"-sDEVICE=jpeg",
		"-dJPEGQ=88",
		"-dTextAlphaBits=4",
		"-dGraphicsAlphaBits=4",
		fmt.Sprintf("-dFirstPage=%d", pageNum),
		fmt.Sprintf("-dLastPage=%d", pageNum),
		fmt.Sprintf("-r%d", dpi),
		"-sOutputFile=" + outJPG,
		"-f", pdfPath,
	}
	if err := runCmd(ctx, e.GSPath, args); err != nil {
		return nil, err
	}
	return os.ReadFile(outJPG)
}

func (e *Engine) renderImages(ctx context.Context, pdfPath, outDir, prefix, gsDevice, ext string, opts renderOpts) ([]string, error) {
	if e.GSPath == "" {
		return nil, errors.New("이미지 변환에는 Ghostscript가 필요합니다")
	}
	dpi := opts.dpi
	if dpi <= 0 {
		dpi = 300
	}
	pattern := filepath.Join(outDir, prefix+"_%04d"+ext)
	args := []string{
		"-dSAFER", "-dNOPAUSE", "-dBATCH", "-dQUIET",
		"-sDEVICE=" + gsDevice,
	}
	if strings.HasPrefix(gsDevice, "jpeg") {
		q := opts.jpegQuality
		if q <= 0 || q > 100 {
			q = 92
		}
		args = append(args, fmt.Sprintf("-dJPEGQ=%d", q))
	}
	if opts.antiAlias {
		args = append(args, "-dTextAlphaBits=4", "-dGraphicsAlphaBits=4")
	}
	args = append(args,
		fmt.Sprintf("-r%d", dpi),
		"-sOutputFile="+pattern,
		"-f", pdfPath,
	)
	if err := runCmd(ctx, e.GSPath, args); err != nil {
		return nil, err
	}
	matches, err := filepath.Glob(filepath.Join(outDir, prefix+"_*"+ext))
	if err != nil {
		return nil, err
	}
	sort.Strings(matches)
	if len(matches) == 0 {
		return nil, errors.New("이미지 출력 페이지가 생성되지 않았습니다")
	}
	return matches, nil
}

func (e *Engine) convertPDFGray(ctx context.Context, inPDF, outPDF string) error {
	args := []string{
		"-dSAFER", "-dNOPAUSE", "-dBATCH", "-dQUIET",
		"-sDEVICE=pdfwrite",
		"-sColorConversionStrategy=Gray",
		"-dProcessColorModel=/DeviceGray",
		"-dAutoRotatePages=/None",
		"-sOutputFile=" + outPDF,
		"-f", inPDF,
	}
	return runCmd(ctx, e.GSPath, args)
}

func (e *Engine) rotatePDF(ctx context.Context, inPDF, outPDF string, degrees int) error {
	if e.GSPath == "" {
		return errors.New("페이지 회전에는 Ghostscript가 필요합니다")
	}
	orient := 0
	switch degrees {
	case 90:
		orient = 3
	case 180:
		orient = 2
	case 270:
		orient = 1
	}
	args := []string{
		"-dSAFER", "-dNOPAUSE", "-dBATCH", "-dQUIET",
		"-sDEVICE=pdfwrite",
		"-dAutoRotatePages=/None",
		"-sOutputFile=" + outPDF,
		"-c", fmt.Sprintf("<</Orientation %d>> setpagedevice", orient),
		"-f", inPDF,
	}
	return runCmd(ctx, e.GSPath, args)
}

func (e *Engine) encryptPDF(ctx context.Context, inPDF, outPDF, password string) error {
	if e.GSPath == "" {
		return errors.New("PDF 암호화에는 Ghostscript가 필요합니다")
	}
	args := []string{
		"-dSAFER", "-dNOPAUSE", "-dBATCH", "-dQUIET",
		"-sDEVICE=pdfwrite",
		"-sOwnerPassword=" + password,
		"-sUserPassword=" + password,
		"-dEncryptionR=3",
		"-dKeyLength=128",
		"-sOutputFile=" + outPDF,
		"-f", inPDF,
	}
	return runCmd(ctx, e.GSPath, args)
}

func runCmd(ctx context.Context, exe string, args []string) error {
	runCtx, cancel := context.WithTimeout(ctx, 3*time.Minute)
	defer cancel()

	cmd := exec.CommandContext(runCtx, exe, args...)
	hideWindowIfWindows(cmd)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg != "" {
			return fmt.Errorf("%s failed: %w (%s)", filepath.Base(exe), err, msg)
		}
		return fmt.Errorf("%s failed: %w", filepath.Base(exe), err)
	}
	return nil
}

func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.Create(dst)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}

// BuildTestPostScript creates a clean PostScript test page wrapped in standard HP PJL headers.
func BuildTestPostScript(jobName string) []byte {
	safeName := strings.NewReplacer("\r", "", "\n", "", `"`, "", `\`, "", "(", "", ")", "").Replace(jobName)
	if strings.TrimSpace(safeName) == "" {
		safeName = "VPrinter_TestPage"
	}
	now := time.Now().Format("2006-01-02 15:04:05")
	ps := fmt.Sprintf("\x1b%%-12345X@PJL JOB NAME=\"%s\"\r\n"+
		"@PJL ENTER LANGUAGE=POSTSCRIPT\r\n"+
		"%%!PS-Adobe-3.0\n"+
		"%%%%Pages: 1\n"+
		"%%%%Page: 1 1\n"+
		"0.14 0.38 0.92 setrgbcolor\n"+
		"72 745 450 36 rectfill\n"+
		"1 1 1 setrgbcolor\n"+
		"/Helvetica-Bold findfont 20 scalefont setfont\n"+
		"86 756 moveto (VPrinter Software IP Printer - Test Page) show\n"+
		"0.12 0.16 0.23 setrgbcolor\n"+
		"/Helvetica-Bold findfont 14 scalefont setfont\n"+
		"72 705 moveto (Pipeline Verification: OK) show\n"+
		"/Helvetica findfont 12 scalefont setfont\n"+
		"72 680 moveto (Protocol: Standard TCP/IP Raw 9100 / LPD 515 + HP PJL + PostScript) show\n"+
		"72 658 moveto (Generated At: %s) show\n"+
		"72 636 moveto (Job Name: %s) show\n"+
		"0.75 0.80 0.88 setrgbcolor\n"+
		"72 618 moveto 522 618 lineto stroke\n"+
		"0.15 0.55 0.25 setrgbcolor\n"+
		"/Helvetica-Bold findfont 12 scalefont setfont\n"+
		"72 590 moveto (PDF / JPG / PNG / Image-PDF Conversion Engine Ready!) show\n"+
		"showpage\n"+
		"%%%%EOF\n"+
		"\x1b%%-12345X@PJL EOJ\r\n\x1b%%-12345X", safeName, now, safeName)
	return []byte(ps)
}
