package main

import (
	"context"
	"crypto/sha256"
	"embed"
	"fmt"
	"os"
	"path/filepath"
	"runtime/debug"

	"github.com/wailsapp/wails/v2"
	"github.com/wailsapp/wails/v2/pkg/options"
	"github.com/wailsapp/wails/v2/pkg/options/assetserver"
	winopts "github.com/wailsapp/wails/v2/pkg/options/windows"
)

//go:embed all:frontend/dist
var assets embed.FS

func main() {
	updated := waitForUpdateParent()
	app := NewApp()
	if logDir := filepath.Join(app.cfgDir, "logs"); os.MkdirAll(logDir, 0o700) == nil {
		if f, err := os.OpenFile(filepath.Join(logDir, "crash.log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600); err == nil {
			_ = debug.SetCrashOutput(f, debug.CrashOptions{})
			_ = f.Close()
		}
	}
	instanceID := "ProcCage-v1-a498a10b"
	if scope := os.Getenv("PROCCAGE_TEST_INSTANCE"); scope != "" {
		sum := sha256.Sum256([]byte(scope))
		instanceID += fmt.Sprintf("-test-%x", sum[:8])
	}

	err := wails.Run(&options.App{
		Title: "ProcCage",
		// The window is sized to the content, not to a screenshot. Height is
		// driven by the layout (fixed status area, one scrolling list, fixed
		// footer), so there is no large blank area to compensate for and no
		// nested scrollbar.
		Width:     360,
		Height:    415,
		MinWidth:  340,
		MinHeight: 360,
		Frameless: true,
		// AlwaysOnTop was removed: a security tool that floats above every
		// window is intrusive during normal work, and the tray already gives a
		// way back to it.
		AlwaysOnTop:       false,
		HideWindowOnClose: true,
		BackgroundColour:  &options.RGBA{R: 18, G: 22, B: 28, A: 255},
		AssetServer: &assetserver.Options{
			Assets: assets,
		},
		OnStartup: app.startup,
		OnDomReady: func(ctx context.Context) {
			if !updated {
				go app.checkUpdate(ctx)
			} else {
				app.updateStatus("已更新至 v" + version)
			}
		},
		SingleInstanceLock: &options.SingleInstanceLock{
			UniqueId:               instanceID,
			OnSecondInstanceLaunch: func(options.SecondInstanceData) { app.showWindow() },
		},
		DragAndDrop: &options.DragAndDrop{
			EnableFileDrop:     true,
			DisableWebViewDrop: false,
			CSSDropProperty:    "--wails-drop-target",
			CSSDropValue:       "drop",
		},
		Bind: []interface{}{
			app,
		},
		Windows: &winopts.Options{
			WindowIsTranslucent: false,
		},
	})

	if err != nil {
		println("Error:", err.Error())
	}
}
