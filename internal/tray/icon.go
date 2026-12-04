package tray

import (
	"bytes"
	"image"
	"image/color"
	"image/png"
	"math"

	"github.com/Mattemagikern/awac/internal/api"
)

const iconSize = 64

type segment struct{ ax, ay, bx, by float64 }

type ring struct{ cx, cy, r float64 }

var (
	strokeWidth = 5.0
	rings       = []ring{{18, 14, 6}, {18, 50, 6}, {46, 50, 6}}
	segments    = []segment{
		{18, 20, 18, 44},
		{46, 44, 46, 24},
		{46, 24, 40, 14},
		{40, 14, 30, 14},
		{30, 14, 36, 8},
		{30, 14, 36, 20},
	}
	dotX, dotY, dotR, dotGap = 51.0, 13.0, 11.0, 4.0
)

func segDist(px, py float64, s segment) float64 {
	dx, dy := s.bx-s.ax, s.by-s.ay
	l2 := dx*dx + dy*dy
	t := 0.0
	if l2 > 0 {
		t = math.Max(0, math.Min(1, ((px-s.ax)*dx+(py-s.ay)*dy)/l2))
	}
	return math.Hypot(px-(s.ax+t*dx), py-(s.ay+t*dy))
}

func onStroke(x, y float64) bool {
	for _, r := range rings {
		if math.Abs(math.Hypot(x-r.cx, y-r.cy)-r.r) <= strokeWidth/2 {
			return true
		}
	}
	for _, s := range segments {
		if segDist(x, y, s) <= strokeWidth/2 {
			return true
		}
	}
	return false
}

type badge int

const (
	badgeNone badge = iota
	badgeDot
	badgeRing
)

func render(fg, dotColor color.NRGBA, b badge) []byte {
	const ss = 4
	img := image.NewNRGBA(image.Rect(0, 0, iconSize, iconSize))
	for py := 0; py < iconSize; py++ {
		for px := 0; px < iconSize; px++ {
			var strokeHits, dotHits float64
			for sy := 0; sy < ss; sy++ {
				for sx := 0; sx < ss; sx++ {
					x := float64(px) + (float64(sx)+0.5)/ss
					y := float64(py) + (float64(sy)+0.5)/ss
					if b != badgeNone {
						d := math.Hypot(x-dotX, y-dotY)
						if d <= dotR && (b == badgeDot || d >= dotR-4) {
							dotHits++
							continue
						}
						if d <= dotR+dotGap {
							continue
						}
					}
					if onStroke(x, y) {
						strokeHits++
					}
				}
			}
			total := strokeHits + dotHits
			if total == 0 {
				continue
			}
			mix := func(a, b uint8) uint8 {
				return uint8((float64(a)*strokeHits + float64(b)*dotHits) / total)
			}
			img.SetNRGBA(px, py, color.NRGBA{
				R: mix(fg.R, dotColor.R),
				G: mix(fg.G, dotColor.G),
				B: mix(fg.B, dotColor.B),
				A: uint8(float64(mix(fg.A, dotColor.A)) * total / (ss * ss)),
			})
		}
	}
	var buf bytes.Buffer
	_ = png.Encode(&buf, img)
	return buf.Bytes()
}

var (
	grey   = color.NRGBA{R: 0x9a, G: 0xa0, B: 0xa6, A: 0xff}
	faint  = color.NRGBA{R: 0x9a, G: 0xa0, B: 0xa6, A: 0x70}
	orange = color.NRGBA{R: 0xf0, G: 0x88, B: 0x3e, A: 0xff}
	red    = color.NRGBA{R: 0xf8, G: 0x51, B: 0x49, A: 0xff}
	black  = color.NRGBA{A: 0xff}
	shadow = color.NRGBA{A: 0x70}
)

type icon struct{ color, template []byte }

var icons = map[string]icon{
	api.KindIdle:    {render(grey, orange, badgeNone), render(black, black, badgeNone)},
	api.KindUnread:  {render(grey, orange, badgeDot), render(black, black, badgeDot)},
	api.KindPaused:  {render(grey, grey, badgeRing), render(black, black, badgeRing)},
	api.KindError:   {render(grey, red, badgeDot), render(black, black, badgeRing)},
	api.KindOffline: {render(faint, faint, badgeNone), render(shadow, shadow, badgeNone)},
}
