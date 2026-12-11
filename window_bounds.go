package main

import (
	"math"

	"github.com/wailsapp/wails/v3/pkg/application"
)

const (
	defaultWindowWidth  = 1420
	defaultWindowHeight = 900
	defaultMinWidth     = 860
	defaultMinHeight    = 580
	fallbackInitWidth   = 1180
	fallbackInitHeight  = 650
	workAreaFillRatio   = 0.92
)

func computeInitialWindowBounds(workArea application.Rect, desiredW, desiredH, minW, minH int) (bounds application.Rect, effMinW, effMinH int) {
	if workArea.Width <= 0 || workArea.Height <= 0 {
		return application.Rect{
			X:      0,
			Y:      0,
			Width:  fallbackInitWidth,
			Height: fallbackInitHeight,
		}, minW, minH
	}

	effMinW = min(minW, workArea.Width)
	effMinH = min(minH, workArea.Height)

	maxW := int(math.Round(float64(workArea.Width) * workAreaFillRatio))
	maxH := int(math.Round(float64(workArea.Height) * workAreaFillRatio))

	maxW = max(effMinW, min(maxW, workArea.Width))
	maxH = max(effMinH, min(maxH, workArea.Height))

	w := max(effMinW, min(desiredW, maxW))
	h := max(effMinH, min(desiredH, maxH))

	x := workArea.X + max(0, (workArea.Width-w)/2)
	y := workArea.Y + max(0, (workArea.Height-h)/2)

	return application.Rect{
		X:      x,
		Y:      y,
		Width:  w,
		Height: h,
	}, effMinW, effMinH
}
