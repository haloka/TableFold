package main

import (
	"log"
	"sync"

	"github.com/haloka/TableFold/frontend"
	"github.com/haloka/TableFold/internal/app"
	"github.com/wailsapp/wails/v3/pkg/application"
	"github.com/wailsapp/wails/v3/pkg/events"
)

func main() {
	svc, err := app.NewTableFoldService("desktop", "0.1.0")
	if err != nil {
		log.Fatalf("init TableFold service: %v", err)
	}
	defer svc.Close()

	wailsApp := application.New(application.Options{
		Name:        "TableFold",
		Description: "Multi-engine DBA workbench for massive sharded tables and GB-scale data (MySQL, PostgreSQL, SQLite, MongoDB, Redis)",
		Services: []application.Service{
			application.NewService(svc),
		},
		Assets: application.AssetOptions{
			Handler: application.AssetFileServerFS(frontend.Assets),
		},
		Mac: application.MacOptions{
			ApplicationShouldTerminateAfterLastWindowClosed: true,
		},
	})

	mainWin := wailsApp.Window.NewWithOptions(application.WebviewWindowOptions{
		Title:              "TableFold",
		Width:              fallbackInitWidth,
		Height:             fallbackInitHeight,
		MinWidth:           defaultMinWidth,
		MinHeight:          defaultMinHeight,
		ZoomControlEnabled: true,
		BackgroundColour:   application.NewRGB(14, 17, 22),
		URL:                "/",
	})

	resolveTargetScreen := func() *application.Screen {
		if screen, err := mainWin.GetScreen(); err == nil && screen != nil {
			return screen
		}
		if primary := wailsApp.Screen.GetPrimary(); primary != nil {
			return primary
		}
		if all := wailsApp.Screen.GetAll(); len(all) > 0 {
			return all[0]
		}
		return nil
	}

	var minSizeMu sync.Mutex
	curMinW, curMinH := defaultMinWidth, defaultMinHeight
	applyMinSizeIfChanged := func(wantW, wantH int) {
		minSizeMu.Lock()
		defer minSizeMu.Unlock()
		if wantW == curMinW && wantH == curMinH {
			return
		}
		curMinW, curMinH = wantW, wantH
		mainWin.SetMinSize(wantW, wantH)
	}

	var fitOnce sync.Once
	fitMainWindowToScreen := func() {
		screen := resolveTargetScreen()
		if screen == nil || screen.WorkArea.Width <= 0 || screen.WorkArea.Height <= 0 {
			return
		}
		if mainWin.IsMaximised() || mainWin.IsFullscreen() {
			return
		}
		rect, effMinW, effMinH := computeInitialWindowBounds(
			screen.WorkArea,
			defaultWindowWidth,
			defaultWindowHeight,
			defaultMinWidth,
			defaultMinHeight,
		)
		applyMinSizeIfChanged(effMinW, effMinH)
		mainWin.SetSize(rect.Width, rect.Height)
		mainWin.SetPosition(rect.X, rect.Y)
	}

	mainWin.OnWindowEvent(events.Common.WindowRuntimeReady, func(_ *application.WindowEvent) {
		fitOnce.Do(fitMainWindowToScreen)
	})
	mainWin.OnWindowEvent(events.Common.WindowShow, func(_ *application.WindowEvent) {
		fitOnce.Do(fitMainWindowToScreen)
	})
	mainWin.OnWindowEvent(events.Common.WindowDPIChanged, func(_ *application.WindowEvent) {
		screen := resolveTargetScreen()
		if screen == nil || screen.WorkArea.Width <= 0 || screen.WorkArea.Height <= 0 {
			return
		}
		applyMinSizeIfChanged(
			min(defaultMinWidth, screen.WorkArea.Width),
			min(defaultMinHeight, screen.WorkArea.Height),
		)
	})

	svc.SetSQLFileDialogs(
		func(title string) (string, error) {
			d := wailsApp.Dialog.OpenFile().
				AttachToWindow(mainWin).
				AddFilter("SQL / Scripts (*.sql, *.redis, *.js, *.txt)", "*.sql;*.redis;*.js;*.mql;*.txt").
				AllowsOtherFileTypes(true)
			if title != "" {
				d.SetMessage(title)
			}
			return d.PromptForSingleSelection()
		},
		func(title, defaultName string) (string, error) {
			d := wailsApp.Dialog.SaveFile().
				AttachToWindow(mainWin).
				SetFilename(defaultName).
				AddFilter("SQL / Scripts (*.sql, *.redis, *.js, *.txt)", "*.sql;*.redis;*.js;*.mql;*.txt").
				AllowsOtherFileTypes(true).
				CanCreateDirectories(true)
			if title != "" {
				d.SetMessage(title)
			}
			return d.PromptForSingleSelection()
		},
	)

	if err := wailsApp.Run(); err != nil {
		log.Fatal(err)
	}
}
