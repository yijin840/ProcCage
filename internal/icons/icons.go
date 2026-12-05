// Package icons extracts the real icon from a Windows executable.
//
// The icon comes from the file's own resource section via ExtractIconExW and is
// converted to PNG with GDI. GDI+ is not used on purpose: it needs a process-wide
// initialisation and a COM apartment, while the conversion needed here is a
// single 32-bit DIB read that plain GDI already provides. That keeps the loaded
// module surface to user32/gdi32/shell32, which the process loads anyway.
package icons

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"image"
	"image/png"
	"os"
	"strings"
	"sync"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	shell32 = windows.NewLazySystemDLL("shell32.dll")
	user32  = windows.NewLazySystemDLL("user32.dll")
	gdi32   = windows.NewLazySystemDLL("gdi32.dll")

	procExtractIconEx       = shell32.NewProc("ExtractIconExW")
	procDestroyIcon         = user32.NewProc("DestroyIcon")
	procGetIconInfo         = user32.NewProc("GetIconInfo")
	procGetDC               = user32.NewProc("GetDC")
	procReleaseDC           = user32.NewProc("ReleaseDC")
	procGetObject           = gdi32.NewProc("GetObjectW")
	procDeleteObject        = gdi32.NewProc("DeleteObject")
	procCreateCompatibleDC  = gdi32.NewProc("CreateCompatibleDC")
	procDeleteDC            = gdi32.NewProc("DeleteDC")
	procSelectObject        = gdi32.NewProc("SelectObject")
	procGetDIBits           = gdi32.NewProc("GetDIBits")
)

// iconInfo mirrors ICONINFO.
type iconInfo struct {
	fIcon    int32
	xHotspot uint32
	yHotspot uint32
	hbmMask  windows.Handle
	hbmColor windows.Handle
}

// bitmap mirrors the leading fields of BITMAP that GetObjectW fills.
type bitmap struct {
	bmType       int32
	bmWidth      int32
	bmHeight     int32
	bmWidthBytes int32
	bmPlanes     uint16
	bmBitsPixel  uint16
	bmBits       uintptr
}

// bitmapInfoHeader mirrors BITMAPINFOHEADER.
type bitmapInfoHeader struct {
	biSize          uint32
	biWidth         int32
	biHeight        int32
	biPlanes        uint16
	biBitCount      uint16
	biCompression   uint32
	biSizeImage     uint32
	biXPelsPerMeter int32
	biYPelsPerMeter int32
	biClrUsed       uint32
	biClrImportant  uint32
}

// Library caches extracted icons. The cache is keyed by lower-cased path because
// Windows paths are case-insensitive, so two spellings of one executable must
// not produce two entries.
type Library struct {
	mu    sync.Mutex
	cache map[string]string
}

func New() *Library { return &Library{cache: map[string]string{}} }

// DataURI returns a data: URI for the executable's icon, or "" when it cannot be
// extracted. A caller receiving "" must draw a neutral default; an absent icon
// is not an error the user has to act on.
func (l *Library) DataURI(exePath string) string {
	if exePath == "" {
		return ""
	}
	key := strings.ToLower(exePath)
	l.mu.Lock()
	if v, ok := l.cache[key]; ok {
		l.mu.Unlock()
		return v
	}
	l.mu.Unlock()

	uri := extract(exePath)

	l.mu.Lock()
	l.cache[key] = uri
	l.mu.Unlock()
	return uri
}

func extract(exePath string) string {
	if _, err := os.Stat(exePath); err != nil {
		return ""
	}
	p, err := windows.UTF16PtrFromString(exePath)
	if err != nil {
		return ""
	}

	// Ask how many icons the file has first: a file with none is common enough
	// that allocating for it on every call is wasteful.
	count, _, _ := procExtractIconEx.Call(uintptr(unsafe.Pointer(p)), ^uintptr(0), 0, 0, 0)
	if count == 0 {
		return ""
	}

	large := make([]windows.Handle, 1)
	small := make([]windows.Handle, 1)
	got, _, _ := procExtractIconEx.Call(uintptr(unsafe.Pointer(p)), 0,
		uintptr(unsafe.Pointer(&large[0])), uintptr(unsafe.Pointer(&small[0])), 1)
	if got == 0 {
		return ""
	}
	defer func() {
		if large[0] != 0 {
			procDestroyIcon.Call(uintptr(large[0]))
		}
		if small[0] != 0 {
			procDestroyIcon.Call(uintptr(small[0]))
		}
	}()

	// Prefer the large icon: a 32 px icon scaled down stays sharp, while a 16 px
	// icon scaled up does not.
	h := large[0]
	if h == 0 {
		h = small[0]
	}
	if h == 0 {
		return ""
	}

	img, err := hiconToImage(h)
	if err != nil || img == nil {
		return ""
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		return ""
	}
	return "data:image/png;base64," + base64.StdEncoding.EncodeToString(buf.Bytes())
}

// hiconToImage converts an HICON to an RGBA image.
//
// The icon's colour bitmap is read back as a top-down 32-bit DIB, which carries
// the alpha channel for modern icons. Older icons have no alpha at all (every
// alpha byte is zero), and those are made fully opaque so they render instead of
// coming out blank.
func hiconToImage(hIcon windows.Handle) (image.Image, error) {
	var ii iconInfo
	if r, _, err := procGetIconInfo.Call(uintptr(hIcon), uintptr(unsafe.Pointer(&ii))); r == 0 {
		return nil, fmt.Errorf("GetIconInfo: %v", err)
	}
	defer func() {
		if ii.hbmMask != 0 {
			procDeleteObject.Call(uintptr(ii.hbmMask))
		}
		if ii.hbmColor != 0 {
			procDeleteObject.Call(uintptr(ii.hbmColor))
		}
	}()
	if ii.hbmColor == 0 {
		return nil, fmt.Errorf("icon has no colour bitmap")
	}

	var bm bitmap
	if r, _, err := procGetObject.Call(uintptr(ii.hbmColor), unsafe.Sizeof(bm), uintptr(unsafe.Pointer(&bm))); r == 0 {
		return nil, fmt.Errorf("GetObject: %v", err)
	}
	w, h := bm.bmWidth, bm.bmHeight
	// An icon larger than this is not a real application icon; refusing keeps a
	// malformed resource from allocating an enormous buffer.
	if w <= 0 || h <= 0 || w > 256 || h > 256 {
		return nil, fmt.Errorf("icon size out of range: %dx%d", w, h)
	}

	hdc, _, _ := procGetDC.Call(0)
	if hdc == 0 {
		return nil, fmt.Errorf("GetDC failed")
	}
	defer procReleaseDC.Call(0, hdc)

	memDC, _, _ := procCreateCompatibleDC.Call(hdc)
	if memDC == 0 {
		return nil, fmt.Errorf("CreateCompatibleDC failed")
	}
	defer procDeleteDC.Call(memDC)

	old, _, _ := procSelectObject.Call(memDC, uintptr(ii.hbmColor))
	if old == 0 {
		return nil, fmt.Errorf("SelectObject failed")
	}
	defer procSelectObject.Call(memDC, old)

	bi := bitmapInfoHeader{
		biSize:     uint32(unsafe.Sizeof(bitmapInfoHeader{})),
		biWidth:    w,
		biHeight:   -h, // negative height requests a top-down DIB
		biPlanes:   1,
		biBitCount: 32,
	}
	pixels := make([]byte, int(w)*int(h)*4)
	lines, _, _ := procGetDIBits.Call(memDC, uintptr(ii.hbmColor), 0, uintptr(h),
		uintptr(unsafe.Pointer(&pixels[0])), uintptr(unsafe.Pointer(&bi)), 0)
	if lines == 0 {
		return nil, fmt.Errorf("GetDIBits returned no scan lines")
	}

	hasAlpha := false
	for i := 3; i < len(pixels); i += 4 {
		if pixels[i] != 0 {
			hasAlpha = true
			break
		}
	}

	img := image.NewNRGBA(image.Rect(0, 0, int(w), int(h)))
	for y := 0; y < int(h); y++ {
		for x := 0; x < int(w); x++ {
			src := (y*int(w) + x) * 4
			dst := y*img.Stride + x*4
			// The DIB stores BGRA in memory order.
			img.Pix[dst+0] = pixels[src+2]
			img.Pix[dst+1] = pixels[src+1]
			img.Pix[dst+2] = pixels[src+0]
			if hasAlpha {
				img.Pix[dst+3] = pixels[src+3]
			} else {
				img.Pix[dst+3] = 0xFF
			}
		}
	}
	return img, nil
}