package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
)

// OutputFormat enumerates supported output formats.
type OutputFormat string

const (
	FormatPDF       OutputFormat = "pdf"
	FormatPDFImage  OutputFormat = "pdf_image"
	FormatPNG       OutputFormat = "png"
	FormatJPG       OutputFormat = "jpg"
	FormatBMP       OutputFormat = "bmp"
	FormatTIFF      OutputFormat = "tiff"
	FormatPDFAndJPG OutputFormat = "pdf_and_jpg"
)

// ReplaceRule replaces patterns in the incoming document title before building the filename.
type ReplaceRule struct {
	Pattern     string `json:"pattern"`
	Replacement string `json:"replacement"`
	UseRegex    bool   `json:"use_regex"`
}

// Profile holds output and post-processing settings for a print profile.
type Profile struct {
	ID             string        `json:"id"`
	Name           string        `json:"name"`
	SaveMode       string        `json:"save_mode"` // "ask" (Save As dialog) or "auto" (save directly to SaveDir)
	SaveDir        string        `json:"save_dir"`
	FileTemplate   string        `json:"file_template"` // e.g. "{DOC}" or "{YYYY}{MM}{DD}_{HH}{mm}{ss}_{DOC}"
	OutputFormat   OutputFormat  `json:"output_format"`
	ColorMode      string        `json:"color_mode"`      // "color" (default), "gray", "mono"
	DPI            int           `json:"dpi"`             // 72 ~ 1200
	JPEGQuality    int           `json:"jpeg_quality"`    // 1 ~ 100 (default 92)
	ImagePageMode  string        `json:"image_page_mode"` // "separate", "subfolder", "merge_vertical", "zip"
	PageRotate     int           `json:"page_rotate"`     // 0, 90, 180, 270
	PDFPassword    string        `json:"pdf_password"`
	AutoOpen       bool          `json:"auto_open"`
	PlaySound      bool          `json:"play_sound"`
	KeepMetadata   bool          `json:"keep_metadata"` // false(default): strip PDF Title & Author metadata
	KeepRawSpool   bool          `json:"keep_raw_spool"`
	DocNameReplace []ReplaceRule `json:"doc_name_replace"`
}

// Config is the top-level persisted application configuration.
type Config struct {
	ListenAddr      string            `json:"listen_addr"`                // e.g. "0.0.0.0:9100" or "127.0.0.1:9100"
	LPDEnabled      bool              `json:"lpd_enabled"`                // RFC 1179 LPR/LPD server
	LPDAddr         string            `json:"lpd_addr"`                   // e.g. "0.0.0.0:515"
	SNMPEnabled     bool              `json:"snmp_enabled"`               // Optional UDP 161 printer status responder
	SNMPAddr        string            `json:"snmp_addr"`                  // e.g. "0.0.0.0:161"
	WebAddr         string            `json:"web_addr"`                   // e.g. "127.0.0.1:19100"
	GhostscriptExe  string            `json:"ghostscript_exe"`            // auto-detected if empty
	GhostPCLExe     string            `json:"ghostpcl_exe"`               // auto-detected if empty
	CombineMode     bool              `json:"combine_mode"`               // Queue jobs to merge into one output
	TrayBalloon     bool              `json:"tray_balloon"`               // Show Windows tray notification on completion
	ActiveProfile   string            `json:"active_profile"`             // Default active profile ID
	PrinterProfiles map[string]string `json:"printer_profiles,omitempty"` // Optional map: PrinterName or IP -> ProfileID
	Profiles        []Profile         `json:"profiles"`
}

// HistoryItem records one completed conversion job.
type HistoryItem struct {
	ID          string   `json:"id"`
	Timestamp   string   `json:"timestamp"`
	JobName     string   `json:"job_name"`
	PrinterName string   `json:"printer_name,omitempty"`
	SourceIP    string   `json:"source_ip,omitempty"`
	Protocol    string   `json:"protocol,omitempty"`
	Language    string   `json:"language"`
	Format      string   `json:"format"`
	PageCount   int      `json:"page_count,omitempty"`
	OutputFiles []string `json:"output_files"`
	CachedPDF   string   `json:"cached_pdf,omitempty"`
	SizeBytes   int64    `json:"size_bytes"`
	ProfileName string   `json:"profile_name"`
	Status      string   `json:"status"`
	ErrorMsg    string   `json:"error_msg,omitempty"`
}

// Manager provides thread-safe config & history persistence.
type Manager struct {
	mu          sync.RWMutex
	configDir   string
	configPath  string
	historyPath string
	cfg         Config
	history     []HistoryItem
}

// DefaultSaveDir returns a sensible default output directory under the user's Documents folder.
func DefaultSaveDir() string {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return filepath.Join(".", "output")
	}
	return filepath.Join(home, "Documents", "VPrinter")
}

// DefaultConfig returns a valid initial configuration with built-in output presets.
func DefaultConfig() Config {
	commonRules := []ReplaceRule{
		{Pattern: "Microsoft Word - ", Replacement: "", UseRegex: false},
		{Pattern: "Microsoft PowerPoint - ", Replacement: "", UseRegex: false},
	}
	return Config{
		ListenAddr:      "0.0.0.0:9100",
		LPDEnabled:      true,
		LPDAddr:         "0.0.0.0:515",
		SNMPEnabled:     false,
		SNMPAddr:        "0.0.0.0:161",
		WebAddr:         "127.0.0.1:9180",
		CombineMode:     false,
		TrayBalloon:     true,
		ActiveProfile:   "default",
		PrinterProfiles: map[string]string{},
		Profiles: []Profile{
			{
				ID:             "default",
				Name:           "기본 PDF 저장 (고화질 벡터)",
				SaveMode:       "ask",
				SaveDir:        DefaultSaveDir(),
				FileTemplate:   "{DOC}",
				OutputFormat:   FormatPDF,
				ColorMode:      "color",
				DPI:            600,
				JPEGQuality:    92,
				ImagePageMode:  "separate",
				PageRotate:     0,
				AutoOpen:       false,
				PlaySound:      true,
				KeepRawSpool:   false,
				DocNameReplace: commonRules,
			},
			{
				ID:             "jpg-high",
				Name:           "JPG 고화질 이미지 변환",
				SaveMode:       "ask",
				SaveDir:        DefaultSaveDir(),
				FileTemplate:   "{DOC}",
				OutputFormat:   FormatJPG,
				ColorMode:      "color",
				DPI:            300,
				JPEGQuality:    95,
				ImagePageMode:  "separate",
				PageRotate:     0,
				AutoOpen:       false,
				PlaySound:      true,
				DocNameReplace: commonRules,
			},
			{
				ID:             "jpg-merged",
				Name:           "JPG 세로 합본 (단일 긴 이미지)",
				SaveMode:       "ask",
				SaveDir:        DefaultSaveDir(),
				FileTemplate:   "{DOC}_합본",
				OutputFormat:   FormatJPG,
				ColorMode:      "color",
				DPI:            200,
				JPEGQuality:    92,
				ImagePageMode:  "merge_vertical",
				PageRotate:     0,
				AutoOpen:       false,
				PlaySound:      true,
				DocNameReplace: commonRules,
			},
			{
				ID:             "image-pdf",
				Name:           "이미지 PDF (스캔본 형태·고호환)",
				SaveMode:       "ask",
				SaveDir:        DefaultSaveDir(),
				FileTemplate:   "{DOC}_img",
				OutputFormat:   FormatPDFImage,
				ColorMode:      "color",
				DPI:            300,
				JPEGQuality:    92,
				ImagePageMode:  "separate",
				PageRotate:     0,
				AutoOpen:       false,
				PlaySound:      true,
				DocNameReplace: commonRules,
			},
			{
				ID:             "png-export",
				Name:           "PNG 무손실 이미지 저장",
				SaveMode:       "ask",
				SaveDir:        DefaultSaveDir(),
				FileTemplate:   "{DOC}",
				OutputFormat:   FormatPNG,
				ColorMode:      "color",
				DPI:            300,
				JPEGQuality:    92,
				ImagePageMode:  "separate",
				PageRotate:     0,
				AutoOpen:       false,
				PlaySound:      true,
				DocNameReplace: commonRules,
			},
			{
				ID:             "pdf-and-jpg",
				Name:           "PDF + JPG 동시 저장",
				SaveMode:       "auto",
				SaveDir:        DefaultSaveDir(),
				FileTemplate:   "{DOC}",
				OutputFormat:   FormatPDFAndJPG,
				ColorMode:      "color",
				DPI:            300,
				JPEGQuality:    92,
				ImagePageMode:  "separate",
				PageRotate:     0,
				AutoOpen:       false,
				PlaySound:      true,
				DocNameReplace: commonRules,
			},
		},
	}
}

// NewManager loads or initializes config.json and history.json in configDir.
func NewManager(configDir string) (*Manager, error) {
	if err := os.MkdirAll(configDir, 0o755); err != nil {
		return nil, fmt.Errorf("create config dir: %w", err)
	}
	m := &Manager{
		configDir:   configDir,
		configPath:  filepath.Join(configDir, "config.json"),
		historyPath: filepath.Join(configDir, "history.json"),
		cfg:         DefaultConfig(),
	}
	if err := m.loadConfig(); err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	_ = m.loadHistory()
	return m, nil
}

// ConfigDir returns the directory holding configuration, history, and cache files.
func (m *Manager) ConfigDir() string {
	return m.configDir
}

func (m *Manager) loadConfig() error {
	b, err := os.ReadFile(m.configPath)
	if err != nil {
		return err
	}
	// Start with defaults so newly introduced boolean/addr fields get sensible values when upgrading.
	loaded := DefaultConfig()
	loaded.Profiles = nil
	if err := json.Unmarshal(b, &loaded); err != nil {
		return fmt.Errorf("parse config.json: %w", err)
	}
	if loaded.ListenAddr == "" {
		loaded.ListenAddr = "0.0.0.0:9100"
	}
	if loaded.LPDAddr == "" {
		loaded.LPDAddr = "0.0.0.0:515"
	}
	if loaded.SNMPAddr == "" {
		loaded.SNMPAddr = "0.0.0.0:161"
	}
	// Migrate legacy v1 config (127.0.0.1:19100 falls inside Hyper-V/WSL excluded dynamic port ranges on Windows).
	if loaded.WebAddr == "" || loaded.WebAddr == "127.0.0.1:19100" {
		loaded.WebAddr = "127.0.0.1:9180"
		if loaded.ListenAddr == "127.0.0.1:9100" {
			loaded.ListenAddr = "0.0.0.0:9100"
		}
	}
	if loaded.PrinterProfiles == nil {
		loaded.PrinterProfiles = map[string]string{}
	}
	if len(loaded.Profiles) == 0 {
		loaded.Profiles = DefaultConfig().Profiles
		loaded.ActiveProfile = "default"
	}
	if loaded.ActiveProfile == "" {
		loaded.ActiveProfile = loaded.Profiles[0].ID
	}
	// Ensure a JPG preset exists when upgrading from older 3-profile configs.
	hasJPG := false
	for i := range loaded.Profiles {
		if loaded.Profiles[i].SaveMode == "" {
			loaded.Profiles[i].SaveMode = "ask"
			loaded.Profiles[i].PlaySound = true
		}
		normalizeProfile(&loaded.Profiles[i])
		if loaded.Profiles[i].OutputFormat == FormatJPG {
			hasJPG = true
		}
	}
	if !hasJPG {
		for _, dp := range DefaultConfig().Profiles {
			if dp.ID == "jpg-high" || dp.ID == "jpg-merged" {
				loaded.Profiles = append(loaded.Profiles, dp)
			}
		}
	}
	m.cfg = loaded
	return nil
}

func (m *Manager) saveConfigLocked() error {
	b, err := json.MarshalIndent(m.cfg, "", "  ")
	if err != nil {
		return err
	}
	tmp := m.configPath + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, m.configPath)
}

// Get returns a deep copy of the current Config.
func (m *Manager) Get() Config {
	m.mu.RLock()
	defer m.mu.RUnlock()
	cp := m.cfg
	cp.Profiles = make([]Profile, len(m.cfg.Profiles))
	for i, p := range m.cfg.Profiles {
		cp.Profiles[i] = p
		if len(p.DocNameReplace) > 0 {
			cp.Profiles[i].DocNameReplace = append([]ReplaceRule(nil), p.DocNameReplace...)
		}
	}
	cp.PrinterProfiles = make(map[string]string, len(m.cfg.PrinterProfiles))
	for k, v := range m.cfg.PrinterProfiles {
		cp.PrinterProfiles[k] = v
	}
	return cp
}

// Update replaces and saves the configuration.
func (m *Manager) Update(next Config) error {
	if strings.TrimSpace(next.ListenAddr) == "" {
		next.ListenAddr = "0.0.0.0:9100"
	}
	if strings.TrimSpace(next.LPDAddr) == "" {
		next.LPDAddr = "0.0.0.0:515"
	}
	if strings.TrimSpace(next.SNMPAddr) == "" {
		next.SNMPAddr = "0.0.0.0:161"
	}
	if strings.TrimSpace(next.WebAddr) == "" {
		next.WebAddr = "127.0.0.1:9180"
	}
	if next.PrinterProfiles == nil {
		next.PrinterProfiles = map[string]string{}
	}
	if err := ValidateToolPath(next.GhostscriptExe, "ghostscript"); err != nil {
		return err
	}
	if err := ValidateToolPath(next.GhostPCLExe, "ghostpcl"); err != nil {
		return err
	}
	if len(next.Profiles) == 0 {
		return errors.New("최소 1개 이상의 프로필이 필요합니다")
	}
	for i := range next.Profiles {
		normalizeProfile(&next.Profiles[i])
	}
	found := false
	for _, p := range next.Profiles {
		if p.ID == next.ActiveProfile {
			found = true
			break
		}
	}
	if !found {
		next.ActiveProfile = next.Profiles[0].ID
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	m.cfg = next
	return m.saveConfigLocked()
}

// SetCombineMode updates combine mode and persists config.
func (m *Manager) SetCombineMode(on bool) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.cfg.CombineMode = on
	return m.saveConfigLocked()
}

// SetActiveSaveMode switches the active profile between "ask" (Save As) and "auto".
func (m *Manager) SetActiveSaveMode(mode string) error {
	if mode != "ask" && mode != "auto" {
		return errors.New("save_mode must be 'ask' or 'auto'")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	for i := range m.cfg.Profiles {
		if m.cfg.Profiles[i].ID == m.cfg.ActiveProfile {
			m.cfg.Profiles[i].SaveMode = mode
			break
		}
	}
	return m.saveConfigLocked()
}

// SetActiveFormat switches the output format of the active profile immediately.
func (m *Manager) SetActiveFormat(format OutputFormat) error {
	switch format {
	case FormatPDF, FormatPDFImage, FormatPNG, FormatJPG, FormatBMP, FormatTIFF, FormatPDFAndJPG:
	default:
		return fmt.Errorf("지원하지 않는 출력 형식입니다: %s", format)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	for i := range m.cfg.Profiles {
		if m.cfg.Profiles[i].ID == m.cfg.ActiveProfile {
			m.cfg.Profiles[i].OutputFormat = format
			normalizeProfile(&m.cfg.Profiles[i])
			break
		}
	}
	return m.saveConfigLocked()
}

// SetActiveColorMode switches the color mode ("color", "gray", "mono") of the active profile.
func (m *Manager) SetActiveColorMode(colorMode string) error {
	switch colorMode {
	case "color", "gray", "mono":
	default:
		return fmt.Errorf("지원하지 않는 색상 모드입니다: %s", colorMode)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	for i := range m.cfg.Profiles {
		if m.cfg.Profiles[i].ID == m.cfg.ActiveProfile {
			m.cfg.Profiles[i].ColorMode = colorMode
			break
		}
	}
	return m.saveConfigLocked()
}

// SetActiveDPI updates the output resolution (72~1200 DPI) of the active profile.
func (m *Manager) SetActiveDPI(dpi int) error {
	if dpi < 72 || dpi > 1200 {
		return errors.New("출력 해상도(DPI)는 72에서 1200 사이로 지정해야 합니다")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	for i := range m.cfg.Profiles {
		if m.cfg.Profiles[i].ID == m.cfg.ActiveProfile {
			m.cfg.Profiles[i].DPI = dpi
			break
		}
	}
	return m.saveConfigLocked()
}

// SetActiveSaveDir updates the save directory of the active profile.
func (m *Manager) SetActiveSaveDir(dir string) error {
	dir = strings.TrimSpace(dir)
	if dir == "" {
		return errors.New("저장 폴더 경로가 비어 있습니다")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	for i := range m.cfg.Profiles {
		if m.cfg.Profiles[i].ID == m.cfg.ActiveProfile {
			m.cfg.Profiles[i].SaveDir = dir
			break
		}
	}
	return m.saveConfigLocked()
}

// SetActiveProfile switches the currently active profile by ID.
func (m *Manager) SetActiveProfile(id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, p := range m.cfg.Profiles {
		if p.ID == id {
			m.cfg.ActiveProfile = id
			return m.saveConfigLocked()
		}
	}
	return fmt.Errorf("프로필을 찾을 수 없습니다: %s", id)
}

// SetPrinterProfile binds a Windows printer name or IP address to a specific profile ID (empty profileID clears binding).
func (m *Manager) SetPrinterProfile(key, profileID string) error {
	key = strings.TrimSpace(key)
	if key == "" {
		return errors.New("프린터 이름 또는 IP가 비어 있습니다")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.cfg.PrinterProfiles == nil {
		m.cfg.PrinterProfiles = map[string]string{}
	}
	if strings.TrimSpace(profileID) == "" {
		delete(m.cfg.PrinterProfiles, key)
	} else {
		m.cfg.PrinterProfiles[key] = profileID
	}
	return m.saveConfigLocked()
}

// SetDetectedTools fills in Ghostscript/GhostPCL paths if currently unset.
func (m *Manager) SetDetectedTools(gsPath, gpclPath string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	changed := false
	if m.cfg.GhostscriptExe == "" && gsPath != "" {
		m.cfg.GhostscriptExe = gsPath
		changed = true
	}
	if m.cfg.GhostPCLExe == "" && gpclPath != "" {
		m.cfg.GhostPCLExe = gpclPath
		changed = true
	}
	if changed {
		_ = m.saveConfigLocked()
	}
}

// ActiveProfile returns the currently active Profile.
func (m *Manager) ActiveProfile() Profile {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.activeProfileLocked()
}

func (m *Manager) activeProfileLocked() Profile {
	for _, p := range m.cfg.Profiles {
		if p.ID == m.cfg.ActiveProfile {
			return p
		}
	}
	if len(m.cfg.Profiles) > 0 {
		return m.cfg.Profiles[0]
	}
	return DefaultConfig().Profiles[0]
}

// ProfileForJob resolves a printer-specific or IP-specific profile if bound, otherwise returns ActiveProfile.
func (m *Manager) ProfileForJob(printerName, localIP string) Profile {
	m.mu.RLock()
	defer m.mu.RUnlock()

	lookup := func(key string) (Profile, bool) {
		if key == "" || len(m.cfg.PrinterProfiles) == 0 {
			return Profile{}, false
		}
		profID := m.cfg.PrinterProfiles[key]
		if profID == "" {
			return Profile{}, false
		}
		for _, p := range m.cfg.Profiles {
			if p.ID == profID {
				return p, true
			}
		}
		return Profile{}, false
	}

	if p, ok := lookup(strings.TrimSpace(printerName)); ok {
		return p
	}
	if p, ok := lookup(strings.TrimSpace(localIP)); ok {
		return p
	}
	return m.activeProfileLocked()
}

func normalizeProfile(p *Profile) {
	if strings.TrimSpace(p.ID) == "" {
		p.ID = fmt.Sprintf("profile_%d", time.Now().UnixNano())
	}
	if strings.TrimSpace(p.Name) == "" {
		p.Name = p.ID
	}
	if p.SaveMode != "ask" && p.SaveMode != "auto" {
		p.SaveMode = "ask"
	}
	if strings.TrimSpace(p.SaveDir) == "" {
		p.SaveDir = DefaultSaveDir()
	}
	if strings.TrimSpace(p.FileTemplate) == "" {
		p.FileTemplate = "{DOC}"
	}
	switch p.ColorMode {
	case "color", "gray", "mono":
	default:
		p.ColorMode = "color"
	}
	if p.DPI < 72 || p.DPI > 1200 {
		if p.OutputFormat == FormatJPG || p.OutputFormat == FormatPNG || p.OutputFormat == FormatPDFImage {
			p.DPI = 300
		} else {
			p.DPI = 600
		}
	}
	if p.JPEGQuality < 1 || p.JPEGQuality > 100 {
		p.JPEGQuality = 92
	}
	switch p.ImagePageMode {
	case "separate", "subfolder", "merge_vertical", "zip":
	default:
		p.ImagePageMode = "separate"
	}
	switch p.PageRotate {
	case 0, 90, 180, 270:
	default:
		p.PageRotate = 0
	}
	switch p.OutputFormat {
	case FormatPDF, FormatPDFImage, FormatPNG, FormatJPG, FormatBMP, FormatTIFF, FormatPDFAndJPG:
	default:
		p.OutputFormat = FormatPDF
	}
}

func (m *Manager) loadHistory() error {
	b, err := os.ReadFile(m.historyPath)
	if err != nil {
		return err
	}
	var items []HistoryItem
	if err := json.Unmarshal(b, &items); err != nil {
		return err
	}
	m.history = items
	return nil
}

func (m *Manager) saveHistoryLocked() error {
	b, err := json.MarshalIndent(m.history, "", "  ")
	if err != nil {
		return err
	}
	tmp := m.historyPath + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, m.historyPath)
}

// AddHistory prepends a history item (retaining up to 200 items and pruning evicted cached PDFs).
func (m *Manager) AddHistory(item HistoryItem) HistoryItem {
	m.mu.Lock()
	defer m.mu.Unlock()
	if item.ID == "" {
		item.ID = fmt.Sprintf("%d", time.Now().UnixNano())
	}
	if item.Timestamp == "" {
		item.Timestamp = time.Now().Format("2006-01-02 15:04:05")
	}
	m.history = append([]HistoryItem{item}, m.history...)
	// Keep cached intermediate PDFs only for the latest 30 jobs to bound disk usage.
	for i := range m.history {
		if i >= 30 && m.history[i].CachedPDF != "" {
			_ = os.Remove(m.history[i].CachedPDF)
			m.history[i].CachedPDF = ""
		}
	}
	if len(m.history) > 200 {
		for _, old := range m.history[200:] {
			if old.CachedPDF != "" {
				_ = os.Remove(old.CachedPDF)
			}
		}
		m.history = m.history[:200]
	}
	_ = m.saveHistoryLocked()
	return item
}

// ListHistory returns a copy of conversion history (newest first).
func (m *Manager) ListHistory() []HistoryItem {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]HistoryItem, len(m.history))
	copy(out, m.history)
	return out
}

// GetHistory returns a history item by ID.
func (m *Manager) GetHistory(id string) (HistoryItem, bool) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	for _, it := range m.history {
		if it.ID == id {
			return it, true
		}
	}
	return HistoryItem{}, false
}

// ClearHistory clears stored conversion history and removes cached intermediate PDFs.
func (m *Manager) ClearHistory() {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, it := range m.history {
		if it.CachedPDF != "" {
			_ = os.Remove(it.CachedPDF)
		}
	}
	m.history = nil
	_ = m.saveHistoryLocked()
}

// ExpandPathPlaceholders resolves dynamic date/doc placeholders in save paths and filenames.
func ExpandPathPlaceholders(tmpl, docName, printerName string, now time.Time) string {
	if strings.TrimSpace(printerName) == "" {
		printerName = "VPrinter"
	}
	replacer := strings.NewReplacer(
		"{YYYY}", now.Format("2006"),
		"{MM}", now.Format("01"),
		"{DD}", now.Format("02"),
		"{HH}", now.Format("15"),
		"{mm}", now.Format("04"),
		"{ss}", now.Format("05"),
		"{DOC}", docName,
		"{PRINTER}", SanitizeFilename(printerName),
	)
	return replacer.Replace(tmpl)
}

// ApplyDocNameRules applies user-configured literal or regex replacements to a document title.
func ApplyDocNameRules(docName string, rules []ReplaceRule) string {
	res := strings.TrimSpace(docName)
	for _, r := range rules {
		if r.Pattern == "" {
			continue
		}
		if r.UseRegex {
			if re, err := regexp.Compile(r.Pattern); err == nil {
				res = re.ReplaceAllString(res, r.Replacement)
			}
		} else {
			res = strings.ReplaceAll(res, r.Pattern, r.Replacement)
		}
	}
	return SanitizeFilename(res)
}

var (
	invalidWinChars = regexp.MustCompile(`[<>:"/\\|?*\x00-\x1f]+`)
	reValidGSExe    = regexp.MustCompile(`^gswin\d+c?\.exe$`)
	reValidGPCLExe  = regexp.MustCompile(`^g?pcl6.*\.exe$`)
)

// ValidateToolPath ensures user-supplied converter executable paths only reference
// expected Ghostscript or GhostPCL binaries, preventing arbitrary command execution.
func ValidateToolPath(path, kind string) error {
	trimmed := strings.TrimSpace(path)
	if trimmed == "" {
		return nil
	}
	if strings.ContainsAny(trimmed, "\x00\r\n") {
		return fmt.Errorf("실행 파일 경로에 허용되지 않는 제어 문자가 포함되어 있습니다: %s", kind)
	}
	base := strings.ToLower(filepath.Base(trimmed))
	// On Linux/macOS filepath.Base does not split Windows backslashes.
	if i := strings.LastIndexByte(base, '\\'); i >= 0 {
		base = base[i+1:]
	}
	switch kind {
	case "ghostscript":
		switch base {
		case "gs", "gswin32c.exe", "gswin64c.exe", "gswin32.exe", "gswin64.exe":
			return nil
		}
		if reValidGSExe.MatchString(base) {
			return nil
		}
		return fmt.Errorf("허용되지 않는 Ghostscript 실행 파일 이름입니다: %s", base)
	case "ghostpcl":
		switch base {
		case "gpcl6", "pcl6", "gpcl6.exe", "pcl6.exe", "gpcl6win64.exe", "gpcl6win32.exe":
			return nil
		}
		if reValidGPCLExe.MatchString(base) {
			return nil
		}
		return fmt.Errorf("허용되지 않는 GhostPCL 실행 파일 이름입니다: %s", base)
	default:
		return fmt.Errorf("알 수 없는 도구 유형입니다: %s", kind)
	}
}

// SanitizeFilename produces a Windows-safe filename stem without reserved characters.
func SanitizeFilename(name string) string {
	name = strings.TrimSpace(name)
	name = invalidWinChars.ReplaceAllString(name, "_")
	name = strings.Trim(name, ". ")
	if name == "" {
		return "document"
	}
	if len([]rune(name)) > 120 {
		name = string([]rune(name)[:120])
	}
	return name
}

// UniqueFilePath ensures the returned path does not overwrite an existing file.
func UniqueFilePath(dir, baseName, ext string) string {
	if !strings.HasPrefix(ext, ".") && ext != "" {
		ext = "." + ext
	}
	candidate := filepath.Join(dir, baseName+ext)
	if _, err := os.Stat(candidate); errors.Is(err, os.ErrNotExist) {
		return candidate
	}
	for i := 1; i < 10000; i++ {
		candidate = filepath.Join(dir, fmt.Sprintf("%s_(%d)%s", baseName, i, ext))
		if _, err := os.Stat(candidate); errors.Is(err, os.ErrNotExist) {
			return candidate
		}
	}
	return filepath.Join(dir, fmt.Sprintf("%s_%d%s", baseName, time.Now().UnixNano(), ext))
}
