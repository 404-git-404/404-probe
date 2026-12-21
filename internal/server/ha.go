package server

import "404-probe/internal/ha"

func WithHAStatus(status func() ha.Status) Option {
	return func(app *App) error {
		app.haStatus = status
		return nil
	}
}

func (a *App) HAStatus() ha.Status {
	if a.haStatus == nil {
		return ha.Status{}
	}
	return a.haStatus()
}
