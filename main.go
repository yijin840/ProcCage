package main

import (
	"embed"

	"github.com/wailsapp/wails/v2"
	"github.com/wailsapp/wails/v2/pkg/options"
	"github.com/wailsapp/wails/v2/pkg/options/assetserver"
	winopts "github.com/wailsapp/wails/v2/pkg/options/windows"
)

//go:embed all:frontend/dist
var assets embed.FS

func main() {
	app := NewApp()

	err := wails.Run(&options.App{
		Title: "ProcCage",
		// The window is sized to the content, not to a screenshot. Height is
		// driven by the layout (fixed status area, one scrolling list, fixed
		// footer), so there is no large blank area to compensate for and no
		// nested scrollbar.
		Width:     360,
		Height:    560,
		MinWidth:  340,
		MinHeight: 480,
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
		SingleInstanceLock: &options.SingleInstanceLock{
			UniqueId:               "ProcCage-v1-a498a10b",
			OnSecondInstanceLaunch: func(options.SecondInstanceData) { app.showWindow() },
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
