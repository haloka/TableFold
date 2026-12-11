package main

import (
	"testing"

	"github.com/wailsapp/wails/v3/pkg/application"
)

func TestComputeInitialWindowBounds(t *testing.T) {
	tests := []struct {
		name      string
		workArea  application.Rect
		wantW     int
		wantH     int
		wantMinW  int
		wantMinH  int
		checkRect func(t *testing.T, r application.Rect, wa application.Rect)
	}{
		{
			name:     "2560x1600 at 200% DPI (1280x752 DIP)",
			workArea: application.Rect{X: 0, Y: 0, Width: 1280, Height: 752},
			wantW:    1178,
			wantH:    692,
			wantMinW: defaultMinWidth,
			wantMinH: defaultMinHeight,
		},
		{
			name:     "1920x1080 at 100% DPI (1920x1032 DIP)",
			workArea: application.Rect{X: 0, Y: 0, Width: 1920, Height: 1032},
			wantW:    1420,
			wantH:    900,
			wantMinW: defaultMinWidth,
			wantMinH: defaultMinHeight,
		},
		{
			name:     "1920x1080 at 150% DPI (1280x672 DIP)",
			workArea: application.Rect{X: 0, Y: 0, Width: 1280, Height: 672},
			wantW:    1178,
			wantH:    618,
			wantMinW: defaultMinWidth,
			wantMinH: defaultMinHeight,
		},
		{
			name:     "1920x1080 at 125% DPI (1536x816 DIP)",
			workArea: application.Rect{X: 0, Y: 0, Width: 1536, Height: 816},
			wantW:    1413,
			wantH:    751,
			wantMinW: defaultMinWidth,
			wantMinH: defaultMinHeight,
		},
		{
			name:     "1366x768 at 100% DPI (1366x720 DIP)",
			workArea: application.Rect{X: 0, Y: 0, Width: 1366, Height: 720},
			wantW:    1257,
			wantH:    662,
			wantMinW: defaultMinWidth,
			wantMinH: defaultMinHeight,
		},
		{
			name:     "Secondary monitor with negative X and offset Y",
			workArea: application.Rect{X: -1280, Y: 100, Width: 1280, Height: 752},
			wantW:    1178,
			wantH:    692,
			wantMinW: defaultMinWidth,
			wantMinH: defaultMinHeight,
		},
		{
			name:     "Tiny screen smaller than default min size",
			workArea: application.Rect{X: 0, Y: 0, Width: 800, Height: 500},
			wantW:    800,
			wantH:    500,
			wantMinW: 800,
			wantMinH: 500,
		},
		{
			name:     "Zero workArea returns fallback",
			workArea: application.Rect{},
			wantW:    fallbackInitWidth,
			wantH:    fallbackInitHeight,
			wantMinW: defaultMinWidth,
			wantMinH: defaultMinHeight,
			checkRect: func(t *testing.T, r application.Rect, _ application.Rect) {
				t.Helper()
				if r.X != 0 || r.Y != 0 {
					t.Fatalf("expected fallback origin (0,0), got (%d,%d)", r.X, r.Y)
				}
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, effMinW, effMinH := computeInitialWindowBounds(
				tc.workArea,
				defaultWindowWidth,
				defaultWindowHeight,
				defaultMinWidth,
				defaultMinHeight,
			)
			if got.Width != tc.wantW || got.Height != tc.wantH {
				t.Fatalf("bounds size = %dx%d, want %dx%d", got.Width, got.Height, tc.wantW, tc.wantH)
			}
			if effMinW != tc.wantMinW || effMinH != tc.wantMinH {
				t.Fatalf("effMin = %dx%d, want %dx%d", effMinW, effMinH, tc.wantMinW, tc.wantMinH)
			}
			if tc.checkRect != nil {
				tc.checkRect(t, got, tc.workArea)
				return
			}
			if got.X < tc.workArea.X || got.Y < tc.workArea.Y {
				t.Fatalf("window origin (%d,%d) outside workArea origin (%d,%d)", got.X, got.Y, tc.workArea.X, tc.workArea.Y)
			}
			if got.X+got.Width > tc.workArea.X+tc.workArea.Width || got.Y+got.Height > tc.workArea.Y+tc.workArea.Height {
				t.Fatalf("window rect %+v exceeds workArea %+v", got, tc.workArea)
			}
		})
	}
}
