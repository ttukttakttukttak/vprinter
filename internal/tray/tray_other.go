//go:build !windows

package tray

import "context"

type Manager struct{}

func Start(ctx context.Context, tip string, cb Callbacks) *Manager {
	return &Manager{}
}

func (m *Manager) ShowBalloon(title, info string) {}
