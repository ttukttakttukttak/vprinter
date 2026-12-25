package pjl

import (
	"bytes"
	"encoding/hex"
	"strings"
	"unicode/utf16"
	"unicode/utf8"

	"vprinter/internal/winprinter"
)

// Language identifies the page description language carried in a print stream.
type Language string

const (
	LangUnknown    Language = "UNKNOWN"
	LangPostScript Language = "POSTSCRIPT"
	LangPCL5       Language = "PCL5"
	LangPCLXL      Language = "PCLXL"
	LangPDF        Language = "PDF"
)

// Metadata holds parsed HP PJL header metadata and detected payload bounds.
type Metadata struct {
	JobName       string            `json:"job_name"`
	UserName      string            `json:"user_name"`
	DeclaredLang  string            `json:"declared_lang"`
	Language      Language          `json:"language"`
	Settings      map[string]string `json:"settings"`
	PayloadOffset int               `json:"payload_offset"`
	PayloadEnd    int               `json:"payload_end"`
}

var (
	uelSequence = []byte("\x1b%-12345X")
)

// Parse inspects raw bytes from a TCP 9100 print job, extracts PJL headers,
// detects the page description language, and identifies the clean payload slice.
func Parse(raw []byte) Metadata {
	meta := Metadata{
		Language:   LangUnknown,
		Settings:   make(map[string]string),
		PayloadEnd: len(raw),
	}
	if len(raw) == 0 {
		return meta
	}

	pos := 0
	// Skip leading whitespace / NULs / UEL markers.
	for pos < len(raw) {
		if bytes.HasPrefix(raw[pos:], uelSequence) {
			pos += len(uelSequence)
			continue
		}
		if raw[pos] == 0x00 || raw[pos] == '\r' || raw[pos] == '\n' || raw[pos] == ' ' || raw[pos] == '\t' {
			pos++
			continue
		}
		break
	}

	// Scan consecutive @PJL header lines.
	for pos < len(raw) {
		if bytes.HasPrefix(raw[pos:], uelSequence) {
			pos += len(uelSequence)
			continue
		}
		if !hasPrefixFoldASCII(raw[pos:], "@PJL") {
			break
		}
		lineEnd := bytes.IndexByte(raw[pos:], '\n')
		var line []byte
		if lineEnd == -1 {
			line = raw[pos:]
			pos = len(raw)
		} else {
			line = raw[pos : pos+lineEnd]
			pos = pos + lineEnd + 1
		}
		parsePJLLine(decodePJLLine(bytes.TrimSpace(line)), &meta)
		if meta.DeclaredLang != "" && strings.Contains(strings.ToUpper(string(line)), "ENTER") {
			break
		}
	}

	// Skip leading Ctrl-D (EOT) or blank lines right before payload.
	for pos < len(raw) && (raw[pos] == 0x04 || raw[pos] == '\r' || raw[pos] == '\n') {
		pos++
	}
	meta.PayloadOffset = pos

	// Strip trailing UEL / @PJL EOJ / Ctrl-D for PostScript and PDF streams.
	payload := raw[pos:]
	meta.Language = detectLanguage(meta.DeclaredLang, payload)

	// If PJL JobName is missing or a generic placeholder (e.g. "Untitled"), inspect PostScript %%Title:.
	if meta.Language == LangPostScript && IsWeakJobName(meta.JobName) {
		if psTitle := extractPostScriptTitle(payload); !IsWeakJobName(psTitle) {
			meta.JobName = psTitle
		}
	}

	if meta.Language == LangPostScript || meta.Language == LangPDF {
		if idx := bytes.Index(payload, uelSequence); idx > 0 {
			meta.PayloadEnd = pos + idx
			payload = raw[pos:meta.PayloadEnd]
		}
		for len(payload) > 0 && payload[len(payload)-1] == 0x04 {
			meta.PayloadEnd--
			payload = raw[pos:meta.PayloadEnd]
		}
	}

	return meta
}

// ExtractPayload returns the payload bytes stripped of leading/trailing PJL wrappers.
// For PCL5/PCL-XL, GhostPCL handles PJL wrappers natively, so keeping from PayloadOffset
// (or raw if PCL header precedes payload) is safe; here we return the clean slice.
func ExtractPayload(raw []byte, meta Metadata) []byte {
	if meta.PayloadOffset < 0 || meta.PayloadOffset > len(raw) {
		return raw
	}
	end := meta.PayloadEnd
	if end < meta.PayloadOffset || end > len(raw) {
		end = len(raw)
	}
	return raw[meta.PayloadOffset:end]
}

// IsWeakJobName reports whether a job name is empty, mangled by a driver ('~~'/'??'),
// or a generic placeholder like "Untitled" / "Local Downlevel Document".
func IsWeakJobName(name string) bool {
	s := strings.TrimSpace(name)
	if s == "" {
		return true
	}
	lower := strings.ToLower(s)
	switch lower {
	case "untitled", "document", "no title", "noname", "print_job",
		"local downlevel document", "remote downlevel document", "microsoft word":
		return true
	}
	if strings.Contains(s, "~~") || strings.Contains(s, "??") {
		return true
	}
	tildes := strings.Count(s, "~")
	if tildes >= 3 && tildes*3 >= len([]rune(s)) {
		return true
	}
	return false
}

// IsMangledJobName is kept as an alias for IsWeakJobName.
func IsMangledJobName(name string) bool {
	return IsWeakJobName(name)
}

func extractPostScriptTitle(payload []byte) string {
	head := payload
	if len(head) > 8192 {
		head = head[:8192]
	}
	for _, line := range bytes.Split(head, []byte("\n")) {
		trimmed := bytes.TrimSpace(line)
		if !bytes.HasPrefix(trimmed, []byte("%%Title:")) {
			continue
		}
		val := bytes.TrimSpace(trimmed[len("%%Title:"):])
		if len(val) >= 2 && val[0] == '<' && val[len(val)-1] == '>' {
			if decoded, ok := decodePSHexString(val[1 : len(val)-1]); ok {
				return strings.TrimSpace(decoded)
			}
		}
		if len(val) >= 2 && val[0] == '(' && val[len(val)-1] == ')' {
			val = val[1 : len(val)-1]
		}
		unesc := unescapePSOctal(val)
		return strings.TrimSpace(decodeBytesAuto(unesc))
	}
	return ""
}

func decodePSHexString(inner []byte) (string, bool) {
	// Strip ASCII whitespace inside PostScript hex strings.
	clean := make([]byte, 0, len(inner))
	for _, b := range inner {
		if b == ' ' || b == '\t' || b == '\r' || b == '\n' {
			continue
		}
		clean = append(clean, b)
	}
	if len(clean) == 0 || len(clean)%2 != 0 {
		return "", false
	}
	raw := make([]byte, hex.DecodedLen(len(clean)))
	if _, err := hex.Decode(raw, clean); err != nil {
		return "", false
	}
	return decodeBytesAuto(raw), true
}

func decodeBytesAuto(raw []byte) string {
	// UTF-16BE BOM (common in PDF/PS Unicode strings)
	if len(raw) >= 2 && raw[0] == 0xFE && raw[1] == 0xFF {
		return decodeUTF16(raw[2:], true)
	}
	// UTF-16LE BOM
	if len(raw) >= 2 && raw[0] == 0xFF && raw[1] == 0xFE {
		return decodeUTF16(raw[2:], false)
	}
	if utf8.Valid(raw) {
		return string(raw)
	}
	return winprinter.DecodeCP949(raw)
}

func decodeUTF16(b []byte, bigEndian bool) string {
	u16 := make([]uint16, 0, len(b)/2)
	for i := 0; i+1 < len(b); i += 2 {
		var v uint16
		if bigEndian {
			v = uint16(b[i])<<8 | uint16(b[i+1])
		} else {
			v = uint16(b[i]) | uint16(b[i+1])<<8
		}
		if v == 0 {
			break
		}
		u16 = append(u16, v)
	}
	return string(utf16.Decode(u16))
}

func unescapePSOctal(b []byte) []byte {
	if bytes.IndexByte(b, '\\') == -1 {
		return b
	}
	out := make([]byte, 0, len(b))
	for i := 0; i < len(b); i++ {
		if b[i] == '\\' && i+3 < len(b) &&
			b[i+1] >= '0' && b[i+1] <= '7' &&
			b[i+2] >= '0' && b[i+2] <= '7' &&
			b[i+3] >= '0' && b[i+3] <= '7' {
			v := (b[i+1]-'0')*64 + (b[i+2]-'0')*8 + (b[i+3] - '0')
			out = append(out, v)
			i += 3
			continue
		}
		if b[i] == '\\' && i+1 < len(b) {
			i++
			out = append(out, b[i])
			continue
		}
		out = append(out, b[i])
	}
	return out
}

func decodePJLLine(raw []byte) string {
	if utf8.Valid(raw) {
		return string(raw)
	}
	return winprinter.DecodeCP949(raw)
}

func parsePJLLine(line string, meta *Metadata) {
	// Remove leading "@PJL"
	rest := strings.TrimSpace(line[4:])
	if rest == "" {
		return
	}
	upper := strings.ToUpper(rest)

	switch {
	case strings.HasPrefix(upper, "JOB"):
		if v, ok := extractParam(rest, "NAME"); ok && meta.JobName == "" {
			meta.JobName = v
		}
	case strings.HasPrefix(upper, "SET"):
		kv := strings.TrimSpace(rest[3:])
		if eq := strings.IndexByte(kv, '='); eq > 0 {
			k := strings.ToUpper(strings.TrimSpace(kv[:eq]))
			v := strings.Trim(strings.TrimSpace(kv[eq+1:]), `"`)
			meta.Settings[k] = v
			switch k {
			case "JOBNAME", "DOCUMENTNAME", "STRINGCODESET":
				if (k == "JOBNAME" || k == "DOCUMENTNAME") && meta.JobName == "" {
					meta.JobName = v
				}
			case "USERNAME":
				if meta.UserName == "" {
					meta.UserName = v
				}
			}
		}
	case strings.HasPrefix(upper, "ENTER"):
		if v, ok := extractParam(rest, "LANGUAGE"); ok {
			meta.DeclaredLang = strings.ToUpper(strings.TrimSpace(v))
		}
	case strings.HasPrefix(upper, "COMMENT"):
		if v, ok := extractParam(rest, "USERNAME"); ok && meta.UserName == "" {
			meta.UserName = v
		}
	}
}

func extractParam(line, key string) (string, bool) {
	upper := strings.ToUpper(line)
	needle := strings.ToUpper(key)
	idx := 0
	for {
		pos := strings.Index(upper[idx:], needle)
		if pos == -1 {
			return "", false
		}
		abs := idx + pos
		// Ensure key is at word boundary.
		if abs > 0 && isIdentChar(upper[abs-1]) {
			idx = abs + len(needle)
			continue
		}
		after := strings.TrimLeft(line[abs+len(needle):], " \t")
		if !strings.HasPrefix(after, "=") {
			idx = abs + len(needle)
			continue
		}
		valPart := strings.TrimLeft(after[1:], " \t")
		if strings.HasPrefix(valPart, `"`) {
			valPart = valPart[1:]
			if end := strings.IndexByte(valPart, '"'); end >= 0 {
				return valPart[:end], true
			}
			return valPart, true
		}
		fields := strings.Fields(valPart)
		if len(fields) > 0 {
			return fields[0], true
		}
		return "", true
	}
}

func isIdentChar(b byte) bool {
	return (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') || b == '_'
}

func hasPrefixFoldASCII(b []byte, prefix string) bool {
	if len(b) < len(prefix) {
		return false
	}
	for i := 0; i < len(prefix); i++ {
		c := b[i]
		if c >= 'a' && c <= 'z' {
			c -= 'a' - 'A'
		}
		if c != prefix[i] {
			return false
		}
	}
	return true
}

func detectLanguage(declared string, payload []byte) Language {
	// Sniff actual payload magic bytes first when unambiguous.
	head := payload
	if len(head) > 512 {
		head = head[:512]
	}
	trimmed := bytes.TrimLeft(head, " \t\r\n\x00\x04")

	switch {
	case bytes.HasPrefix(trimmed, []byte("%PDF-")):
		return LangPDF
	case bytes.HasPrefix(trimmed, []byte("%!PS")):
		return LangPostScript
	case bytes.Contains(head, []byte(") HP-PCL XL")):
		return LangPCLXL
	}

	// Fall back to declared @PJL ENTER LANGUAGE.
	switch {
	case strings.Contains(declared, "POSTSCRIPT") || declared == "PS":
		return LangPostScript
	case strings.Contains(declared, "PCLXL") || strings.Contains(declared, "PCL6"):
		return LangPCLXL
	case strings.Contains(declared, "PCL"):
		return LangPCL5
	case declared == "PDF":
		return LangPDF
	}

	// Secondary heuristic for PCL5 escape sequences (\x1bE, \x1b&l, \x1b*).
	if len(trimmed) >= 2 && trimmed[0] == 0x1b && (trimmed[1] == 'E' || trimmed[1] == '&' || trimmed[1] == '*') {
		return LangPCL5
	}

	return LangUnknown
}
