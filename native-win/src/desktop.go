package main

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"time"
)

// desktopRuntimeView is written atomically to <dataDir>\desktop-runtime.json in
// --desktop mode once the primary listener is ready (and whenever the optional
// public web service is toggled). The desktop shell polls this file.
type desktopRuntimeView struct {
	PID          int    `json:"pid"`
	Port         int    `json:"port"`
	URL          string `json:"url"`
	WebEnabled   bool   `json:"webEnabled"`
	WebListening bool   `json:"webListening"`
	WebURL       string `json:"webUrl"`
}

// desktopSignal is the small JSON document written to desktop-restart.signal
// when a backup-root change needs the desktop shell to restart the backend.
type desktopSignal struct {
	RequestedAt string `json:"requestedAt"`
	Reason      string `json:"reason,omitempty"`
	PID         int    `json:"pid"`
}

func (a *App) desktopRuntimePath() string {
	return filepath.Join(a.cfg.DataDir, desktopRuntimeFileName)
}

func (a *App) desktopSignalPath(name string) string {
	return filepath.Join(a.cfg.DataDir, name)
}

// writeDesktopRuntime refreshes desktop-runtime.json. It is a no-op outside
// desktop mode or before the primary listener is ready.
func (a *App) writeDesktopRuntime() error {
	if a == nil || !a.cfg.Desktop {
		return nil
	}
	a.runtimeMu.Lock()
	defer a.runtimeMu.Unlock()
	if !a.primaryReady {
		return nil
	}
	listen := a.listen
	_, portStr, _ := net.SplitHostPort(listen)
	port, _ := strconv.Atoi(portStr)
	ws := webServiceView{}
	if a.web != nil {
		ws = a.web.View()
	}
	rt := desktopRuntimeView{
		PID:          os.Getpid(),
		Port:         port,
		URL:          displayURL(listen),
		WebEnabled:   ws.Enabled,
		WebListening: ws.Listening,
		WebURL:       ws.URL,
	}
	data, err := json.MarshalIndent(rt, "", "  ")
	if err != nil {
		return err
	}
	if err := writeFileAtomic(a.desktopRuntimePath(), append(data, '\n'), 0o644); err != nil {
		if a.log != nil {
			a.log.Warnf("desktop: cannot write %s: %v", desktopRuntimeFileName, err)
		}
		return err
	}
	return nil
}

// removeDesktopRuntime deletes desktop-runtime.json during shutdown.
func (a *App) removeDesktopRuntime() {
	if a == nil || !a.cfg.Desktop {
		return
	}
	_ = os.Remove(a.desktopRuntimePath())
}

// writeDesktopRestartSignal asks the desktop shell to restart the backend. It
// is only ever written in --desktop mode; non-desktop callers must report
// restartRequired instead of creating the file.
func (a *App) writeDesktopRestartSignal(reason string) error {
	if a == nil || !a.cfg.Desktop {
		return errors.New("not running in desktop mode")
	}
	sig := desktopSignal{RequestedAt: ts(time.Now()), Reason: reason, PID: os.Getpid()}
	data, err := json.Marshal(sig)
	if err != nil {
		return err
	}
	return writeFileAtomic(a.desktopSignalPath(desktopRestartSignalName), append(data, '\n'), 0o644)
}

// desktopControlEvent is the outcome of checking the control signal files.
type desktopControlEvent int

const (
	desktopControlNone desktopControlEvent = iota
	desktopControlRestart
	desktopControlQuit
)

// checkDesktopControl inspects <dataDir>\desktop-quit.signal and
// desktop-restart.signal. Quit wins when both exist.
func checkDesktopControl(dataDir string) desktopControlEvent {
	if info, err := os.Stat(filepath.Join(dataDir, desktopQuitSignalName)); err == nil && !info.IsDir() {
		return desktopControlQuit
	}
	if info, err := os.Stat(filepath.Join(dataDir, desktopRestartSignalName)); err == nil && !info.IsDir() {
		return desktopControlRestart
	}
	return desktopControlNone
}

// clearDesktopControlSignals removes stale signal files at desktop startup so
// a signal left over from a previous run cannot trigger an immediate exit.
// The shell removes signals after it observes our exit.
func clearDesktopControlSignals(dataDir string) {
	_ = os.Remove(filepath.Join(dataDir, desktopQuitSignalName))
	_ = os.Remove(filepath.Join(dataDir, desktopRestartSignalName))
}

// watchDesktopControls polls the control signals every interval (250ms in
// production) and delivers at most one event, then returns. Cancel ctx to stop.
func watchDesktopControls(ctx context.Context, dataDir string, interval time.Duration, log *AppLog) <-chan desktopControlEvent {
	ch := make(chan desktopControlEvent, 1)
	if interval <= 0 {
		interval = desktopWatchInterval
	}
	go func() {
		t := time.NewTicker(interval)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				ev := checkDesktopControl(dataDir)
				if ev == desktopControlNone {
					continue
				}
				if log != nil {
					label := "restart"
					if ev == desktopControlQuit {
						label = "quit"
					}
					log.Infof("desktop: %s signal received", label)
				}
				select {
				case ch <- ev:
				default:
				}
				return
			}
		}
	}()
	return ch
}

// DesktopMode reports whether this process is running for the desktop shell.
func (a *App) DesktopMode() bool { return a != nil && a.cfg.Desktop }

// desktopHealth is the safe health projection of desktop/web-service state.
func (a *App) desktopHealth() map[string]any {
	out := map[string]any{"enabled": a.cfg.Desktop, "webListen": a.cfg.WebListen}
	if a.web != nil {
		out["webService"] = a.web.View()
	}
	return out
}

// startWebService starts the optional public listener when prefs enable it.
// Called by run() once the primary listener is bound; tests may call it too.
func (a *App) startWebService() {
	if a == nil || a.web == nil {
		return
	}
	a.web.StartIfEnabled()
	_ = a.writeDesktopRuntime()
}

// stopWebService closes the optional public listener during shutdown.
func (a *App) stopWebService(timeout time.Duration) {
	if a == nil || a.web == nil {
		return
	}
	a.web.Stop(timeout)
}

// toggleWebService implements PUT /api/v1/web-service.
func (a *App) toggleWebService(enabled bool) error {
	if a == nil || a.web == nil {
		return ErrWebServiceUnavailable
	}
	return a.web.Toggle(enabled)
}
