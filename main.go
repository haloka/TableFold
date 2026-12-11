package main

import (
	"log"

	"github.com/haloka/TableFold/frontend"
	"github.com/haloka/TableFold/internal/app"
	"github.com/wailsapp/wails/v3/pkg/application"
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
		Title:            "TableFold",
		Width:            1420,
		Height:           900,
		MinWidth:         960,
		MinHeight:        640,
		BackgroundColour: application.NewRGB(14, 17, 22),
		URL:              "/",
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
