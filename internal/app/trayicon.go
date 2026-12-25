package app

import (
	"bytes"
	"image"
	"image/color"
	"image/png"
	"math"
	"sync"
)

// TrayState identifies the three menu bar icon states (Spec 05 §4.1).
type TrayState int

const (
	TrayIdle TrayState = iota
	TrayConnected
	TrayMuted
)

var (
	trayOnce        sync.Once
	trayIdleBytes   []byte
	trayActiveBytes []byte
	trayMutedBytes  []byte
)

// trayIconPNG returns the default idle template icon PNG.
func trayIconPNG() []byte {
	return trayIconForState(TrayIdle)
}

// trayIconForState returns a cached 36×36 (18pt @2x Retina) anti-aliased
// template PNG matching macOS SF Symbols menu bar proportions.
func trayIconForState(st TrayState) []byte {
	trayOnce.Do(func() {
		trayIdleBytes = drawTrayIcon(TrayIdle)
		trayActiveBytes = drawTrayIcon(TrayConnected)
		trayMutedBytes = drawTrayIcon(TrayMuted)
	})
	switch st {
	case TrayMuted:
		return trayMutedBytes
	case TrayConnected:
		return trayActiveBytes
	default:
		return trayIdleBytes
	}
}

// iconSize is 36×36 px (18×18pt @2x Retina, matching native macOS SF Symbols
// menu bar icons). Rendered with 4×4 supersampling for crisp anti-aliased edges.
const (
	iconSize = 36
	ssFactor = 4
)

func drawTrayIcon(st TrayState) []byte {
	img := image.NewNRGBA(image.Rect(0, 0, iconSize, iconSize))

	for py := 0; py < iconSize; py++ {
		for px := 0; px < iconSize; px++ {
			var acc float64
			for sy := 0; sy < ssFactor; sy++ {
				for sx := 0; sx < ssFactor; sx++ {
					x := float64(px) + (float64(sx)+0.5)/float64(ssFactor)
					y := float64(py) + (float64(sy)+0.5)/float64(ssFactor)
					if sampleMic(x, y, st) {
						acc += 1.0
					}
				}
			}
			cov := acc / float64(ssFactor*ssFactor)
			if cov > 0 {
				a := uint8(math.Round(cov * 255))
				img.SetNRGBA(px, py, color.NRGBA{R: 0, G: 0, B: 0, A: a})
			}
		}
	}

	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		return nil
	}
	return buf.Bytes()
}

// sampleMic evaluates an SF-Symbols-inspired microphone icon in 36×36 space.
func sampleMic(x, y float64, st TrayState) bool {
	const (
		cx      = 18.0
		capTopY = 8.4
		capBotY = 17.6
		capR    = 4.2
		strokeR = 1.15 // ~2.3px stroke width (=1.15pt @2x, matches SF Regular)
	)

	// Capsule SDF: rounded vertical segment from (cx, capTopY) to (cx, capBotY).
	dCap := sdSegment(x, y, cx, capTopY, cx, capBotY) - capR
	inCap := false
	if st == TrayIdle {
		// Clean hollow capsule outline when idle (or solid? SF mic.fill vs mic).
		inCap = math.Abs(dCap+strokeR*0.65) <= strokeR*0.95
	} else {
		inCap = dCap <= 0
	}

	// U-cradle arc around lower half of capsule: center (18, 17.2), radius 7.6.
	const (
		arcCY = 17.0
		arcR  = 7.6
	)
	dx, dy := x-cx, y-arcCY
	inCradle := false
	if dy >= 0 {
		// Lower semicircle from 0° to 180°.
		dArc := math.Abs(math.Hypot(dx, dy) - arcR)
		inCradle = dArc <= strokeR
	} else {
		// Rounded vertical endcaps extending 1.6px up from the equator.
		dLeft := sdSegment(x, y, cx-arcR, arcCY, cx-arcR, arcCY-1.6)
		dRight := sdSegment(x, y, cx+arcR, arcCY, cx+arcR, arcCY-1.6)
		inCradle = dLeft <= strokeR || dRight <= strokeR
	}

	// Stem from bottom of cradle to foot, plus sleek rounded foot bar.
	dStem := sdSegment(x, y, cx, arcCY+arcR, cx, 30.2)
	dFoot := sdSegment(x, y, cx-4.8, 30.2, cx+4.8, 30.2)
	inBase := dStem <= strokeR || dFoot <= strokeR

	hit := inCap || inCradle || inBase

	// Connected indicator dot at upper-right.
	if st == TrayConnected {
		if math.Hypot(x-29.0, y-7.5) <= 3.0 {
			hit = true
		}
	}

	// Muted diagonal slash with clean transparent halo cutout.
	if st == TrayMuted {
		dSlash := sdSegment(x, y, 6.8, 6.8, 29.2, 29.2)
		if dSlash <= 1.25 {
			return true
		}
		if dSlash <= 2.95 {
			return false
		}
	}

	return hit
}

// sdSegment returns the Euclidean distance from point (px,py) to segment (ax,ay)-(bx,by).
func sdSegment(px, py, ax, ay, bx, by float64) float64 {
	pax, pay := px-ax, py-ay
	bax, bay := bx-ax, by-ay
	denom := bax*bax + bay*bay
	if denom == 0 {
		return math.Hypot(pax, pay)
	}
	h := (pax*bax + pay*bay) / denom
	if h < 0 {
		h = 0
	} else if h > 1 {
		h = 1
	}
	return math.Hypot(pax-bax*h, pay-bay*h)
}
