package tray

import "vprinter/internal/config"

// MenuState supplies dynamic checkmark and status labels to the system tray popup menu.
type MenuState struct {
	ListenSummary string
	ActiveFormat  config.OutputFormat
	SaveAsk       bool
	CombineMode   bool
}

// Callbacks connects system tray user interactions to application actions.
type Callbacks struct {
	GetState        func() MenuState
	OnOpenUI        func()
	OnOpenSaveDir   func()
	OnTestPrint     func()
	OnResetSpooler  func()
	OnSelectFormat  func(config.OutputFormat)
	OnToggleSaveAsk func()
	OnToggleCombine func()
	OnExit          func()
}
