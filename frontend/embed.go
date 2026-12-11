package frontend

import "embed"

// Assets embeds the compiled frontend bundle (frontend/dist) so both the Wails
// desktop application and the headless server share the exact same UI assets.
//
//go:embed all:dist
var Assets embed.FS
