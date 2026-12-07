package terminal

import (
	"bytes"
	"image"
	"image/color"
	"image/png"
	"math"
	"net/http"
	"strconv"
)

const (
	// ManifestPath is the terminal PWA web app manifest path.
	ManifestPath = "/_herdr/manifest.webmanifest"
	// IconPath180 is the 180x180 terminal PWA icon path.
	IconPath180 = "/_herdr/icon-180.png"
	// IconPath512 is the 512x512 terminal PWA icon path.
	IconPath512 = "/_herdr/icon-512.png"

	// Home-screen launches run standalone, without Safari's address and tool
	// bars, so the terminal keeps more height and stops jumping as they hide.
	pwaHead = `<link rel="manifest" href="` + ManifestPath + `">` +
		`<link rel="apple-touch-icon" href="` + IconPath180 + `">` +
		`<meta name="apple-mobile-web-app-capable" content="yes">` +
		`<meta name="mobile-web-app-capable" content="yes">` +
		`<meta name="apple-mobile-web-app-status-bar-style" content="black">` +
		`<meta name="apple-mobile-web-app-title" content="HerdrTTY">`
	manifestJSON = `{"name":"HerdrTTY","short_name":"HerdrTTY","start_url":"/terminal/","scope":"/",` +
		`"display":"standalone","background_color":"#000000","theme_color":"#000000",` +
		`"icons":[{"src":"` + IconPath180 + `","sizes":"180x180","type":"image/png"},` +
		`{"src":"` + IconPath512 + `","sizes":"512x512","type":"image/png","purpose":"any maskable"}]}`
)

var (
	icon180 = renderIcon(180)
	icon512 = renderIcon(512)
)

// ServePWAAsset serves terminal install metadata without a login: iOS fetches
// the manifest and touch icon outside the page's authenticated requests.
// It deliberately does not claim /apple-touch-icon*.png, which the root Super
// board owns.
func ServePWAAsset(writer http.ResponseWriter, request *http.Request) bool {
	var content []byte
	var contentType string
	switch request.URL.Path {
	case ManifestPath:
		contentType = "application/manifest+json"
		content = []byte(manifestJSON)
	case IconPath180:
		contentType = "image/png"
		content = icon180
	case IconPath512:
		contentType = "image/png"
		content = icon512
	default:
		return false
	}
	if request.Method != http.MethodGet && request.Method != http.MethodHead {
		writer.Header().Set("Allow", "GET, HEAD")
		writer.WriteHeader(http.StatusMethodNotAllowed)
		return true
	}
	writer.Header().Set("Content-Type", contentType)
	writer.Header().Set("Cache-Control", "public, max-age=86400")
	writer.Header().Set("Content-Length", strconv.Itoa(len(content)))
	if request.Method != http.MethodHead {
		_, _ = writer.Write(content)
	}
	return true
}

// renderIcon draws a terminal prompt ">_" on a dark square. iOS applies its
// own rounded mask, and the glyph stays inside the maskable safe zone.
func renderIcon(size int) []byte {
	img := image.NewRGBA(image.Rect(0, 0, size, size))
	background := color.RGBA{0x11, 0x14, 0x1c, 0xff}
	accent := color.RGBA{0x89, 0xb4, 0xfa, 0xff}
	scale := float64(size) / 512
	type segment struct{ x1, y1, x2, y2 float64 }
	strokes := []segment{
		{150, 170, 250, 256}, {250, 256, 150, 342}, // >
		{285, 342, 370, 342}, // _
	}
	radius := 26 * scale
	for y := 0; y < size; y++ {
		for x := 0; x < size; x++ {
			px, py := (float64(x)+0.5)/scale, (float64(y)+0.5)/scale
			distance := math.Inf(1)
			for _, s := range strokes {
				distance = math.Min(distance, segmentDistance(px, py, s.x1, s.y1, s.x2, s.y2))
			}
			coverage := math.Max(0, math.Min(1, radius-distance*scale+0.5))
			img.SetRGBA(x, y, blend(background, accent, coverage))
		}
	}
	var buffer bytes.Buffer
	_ = png.Encode(&buffer, img)
	return buffer.Bytes()
}

func segmentDistance(px, py, x1, y1, x2, y2 float64) float64 {
	dx, dy := x2-x1, y2-y1
	t := math.Max(0, math.Min(1, ((px-x1)*dx+(py-y1)*dy)/(dx*dx+dy*dy)))
	return math.Hypot(px-(x1+t*dx), py-(y1+t*dy))
}

func blend(from, to color.RGBA, amount float64) color.RGBA {
	mix := func(a, b uint8) uint8 { return uint8(math.Round(float64(a) + (float64(b)-float64(a))*amount)) }
	return color.RGBA{mix(from.R, to.R), mix(from.G, to.G), mix(from.B, to.B), 0xff}
}
