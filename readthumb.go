package main

// Paper figures for the Read library: each paper picks a main figure (the
// first image paper.org references, else Fig. 1 / the first image under its
// figures directory) and gets a small cached PNG under <state>/thumbs.
// Never written into the notes tree: paper folders are his files.

import (
	"crypto/sha256"
	"encoding/hex"
	"image"
	"image/color"
	"image/png"
	_ "image/gif"
	_ "image/jpeg"
	"math"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
)

var (
	rePaperImg  = regexp.MustCompile(`(?i)\[\[(?:file:)?([^\[\]|]+?\.(?:png|jpe?g|gif))(?:\]\[[^\]]*\])?\]\]|!\[[^\]]*\]\(([^)\s]+\.(?:png|jpe?g|gif))\)`)
	reFigOne    = regexp.MustCompile(`(?i)(fig(ure)?[_\-\s]?0?1\b|fig[_\-\s]?1\b|_f0?1\b|_fig0?1\b|g001\b)`)
	reImgExts   = map[string]bool{".png": true, ".jpg": true, ".jpeg": true, ".gif": true}
	thumbGenMu  sync.Mutex
	thumbMaxDim = 640
)

// insideDir reports whether p lies inside dir (not dir itself).
func insideDir(p, dir string) bool {
	rel, err := filepath.Rel(filepath.Clean(dir), filepath.Clean(p))
	return err == nil && rel != "." && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// mainFigure returns the path of the image to use as the paper's figure,
// or "" when the folder has none Go can decode.
func mainFigure(paper, text string) string {
	dir := filepath.Dir(paper)
	for _, m := range rePaperImg.FindAllStringSubmatch(text, -1) {
		ref := m[1]
		if ref == "" {
			ref = m[2]
		}
		ref = strings.TrimPrefix(ref, "file:")
		if ref == "" || strings.HasPrefix(ref, "/") || strings.HasPrefix(ref, "~") || strings.Contains(ref, ":") {
			continue
		}
		p := filepath.Clean(filepath.Join(dir, ref))
		if !insideDir(p, dir) {
			continue
		}
		if fi, err := os.Stat(p); err == nil && fi.Mode().IsRegular() {
			return p
		}
	}
	// Fallback: a figures directory (Fig 1 preferred, else first image).
	prio := map[string]int{"figures": 0, "figures_final": 1, "main_figures": 2, "figs": 3, "figure": 4, "images": 5}
	type cand struct {
		path string
		rank int
	}
	var dirs []cand
	ents, err := os.ReadDir(dir)
	if err != nil {
		return ""
	}
	for _, e := range ents {
		if !e.IsDir() || strings.HasPrefix(e.Name(), ".") {
			continue
		}
		l := strings.ToLower(e.Name())
		r, ok := prio[l]
		if !ok {
			if !strings.Contains(l, "fig") {
				continue
			}
			r = 10
		}
		dirs = append(dirs, cand{filepath.Join(dir, e.Name()), r})
	}
	sort.Slice(dirs, func(i, j int) bool {
		if dirs[i].rank != dirs[j].rank {
			return dirs[i].rank < dirs[j].rank
		}
		return dirs[i].path < dirs[j].path
	})
	for _, d := range dirs {
		var imgs []string
		filepath.WalkDir(d.path, func(p string, de os.DirEntry, err error) error {
			if err != nil {
				return nil
			}
			if de.IsDir() {
				if p != d.path && strings.HasPrefix(de.Name(), ".") {
					return filepath.SkipDir
				}
				if strings.Count(p, string(filepath.Separator))-strings.Count(d.path, string(filepath.Separator)) > 1 {
					return filepath.SkipDir
				}
				return nil
			}
			if reImgExts[strings.ToLower(filepath.Ext(de.Name()))] && !strings.HasPrefix(de.Name(), ".") {
				imgs = append(imgs, p)
			}
			return nil
		})
		if len(imgs) == 0 {
			continue
		}
		sort.Strings(imgs)
		for _, p := range imgs {
			if reFigOne.MatchString(filepath.Base(p)) {
				return p
			}
		}
		return imgs[0]
	}
	return ""
}

// thumbURL is the per-paper thumbnail endpoint, or "" when the paper has no
// usable figure.
func thumbURL(paper, text string) string {
	if mainFigure(paper, text) == "" {
		return ""
	}
	return "api/read/thumb?path=" + url.QueryEscape(paper)
}

func thumbKey(paper string) string {
	h := sha256.Sum256([]byte(paper))
	return hex.EncodeToString(h[:8])
}

func thumbCachePath(paper, src string) string {
	fi, err := os.Stat(src)
	if err != nil {
		return ""
	}
	return filepath.Join(stateDir(), "thumbs", thumbKey(paper)+"-"+
		strconv.FormatInt(fi.ModTime().UnixNano(), 10)+"-"+strconv.FormatInt(fi.Size(), 10)+".png")
}

// buildThumb decodes src, scales it to at most thumbMaxDim and writes a PNG.
func buildThumb(src, dst string) error {
	f, err := os.Open(src)
	if err != nil {
		return err
	}
	defer f.Close()
	img, _, err := image.Decode(f)
	if err != nil {
		return err
	}
	small := resizeMax(img, thumbMaxDim)
	if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
		return err
	}
	tmp := dst + ".tmp-" + strconv.Itoa(os.Getpid())
	out, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	if err = png.Encode(out, small); err != nil {
		out.Close()
		os.Remove(tmp)
		return err
	}
	if err = out.Close(); err != nil {
		os.Remove(tmp)
		return err
	}
	if err = os.Rename(tmp, dst); err != nil {
		os.Remove(tmp)
		return err
	}
	// Drop older cached versions of the same paper.
	key := thumbKeyPrefix(dst)
	if ents, err := os.ReadDir(filepath.Dir(dst)); err == nil {
		for _, e := range ents {
			p := filepath.Join(filepath.Dir(dst), e.Name())
			if p != dst && strings.HasPrefix(e.Name(), key+"-") {
				os.Remove(p)
			}
		}
	}
	return nil
}

func thumbKeyPrefix(p string) string {
	b := filepath.Base(p)
	if i := strings.IndexByte(b, '-'); i > 0 {
		return b[:i]
	}
	return b
}

// resizeMax downscales img so its larger side is at most maxDim, averaging
// the source pixels covered by each destination pixel.
func resizeMax(src image.Image, maxDim int) *image.NRGBA {
	b := src.Bounds()
	w, h := b.Dx(), b.Dy()
	if w <= 0 || h <= 0 {
		return image.NewNRGBA(image.Rect(0, 0, 1, 1))
	}
	dw, dh := w, h
	m := w
	if h > m {
		m = h
	}
	if m > maxDim {
		s := float64(maxDim) / float64(m)
		dw, dh = int(math.Round(float64(w)*s)), int(math.Round(float64(h)*s))
	}
	if dw < 1 {
		dw = 1
	}
	if dh < 1 {
		dh = 1
	}
	dst := image.NewNRGBA(image.Rect(0, 0, dw, dh))
	for y := 0; y < dh; y++ {
		sy0 := y * h / dh
		sy1 := (y + 1) * h / dh
		if sy1 <= sy0 {
			sy1 = sy0 + 1
		}
		for x := 0; x < dw; x++ {
			sx0 := x * w / dw
			sx1 := (x + 1) * w / dw
			if sx1 <= sx0 {
				sx1 = sx0 + 1
			}
			var sr, sg, sb, sa, n uint64
			for sy := sy0; sy < sy1; sy++ {
				for sx := sx0; sx < sx1; sx++ {
					r, g, bl, a := src.At(b.Min.X+sx, b.Min.Y+sy).RGBA()
					sr += uint64(r)
					sg += uint64(g)
					sb += uint64(bl)
					sa += uint64(a)
					n++
				}
			}
			ar, ag, ab, aa := sr/n, sg/n, sb/n, sa/n
			if aa > 0 && aa < 65535 {
				// RGBA() is premultiplied; undo for NRGBA.
				ar = ar * 65535 / aa
				ag = ag * 65535 / aa
				ab = ab * 65535 / aa
			}
			dst.SetNRGBA(x, y, color.NRGBA{R: uint8(ar >> 8), G: uint8(ag >> 8), B: uint8(ab >> 8), A: uint8(aa >> 8)})
		}
	}
	return dst
}

// handleReadThumb serves the cached PNG thumbnail for a paper under the
// Read roots. The cache lives in <state>/thumbs, never beside the paper.
func handleReadThumb(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	real, _, err := resolveReadPath(r.URL.Query().Get("path"))
	if err != nil {
		writeJSONError(w, http.StatusNotFound, "no figure")
		return
	}
	allowed := false
	for _, root := range readRoots() {
		if insideDir(real, root) || insideDir(real, readKey(root)) {
			allowed = true
			break
		}
	}
	if !allowed {
		writeJSONError(w, http.StatusNotFound, "no figure")
		return
	}
	data, err := os.ReadFile(real)
	if err != nil {
		writeJSONError(w, http.StatusNotFound, "no figure")
		return
	}
	src := mainFigure(real, string(data))
	if src == "" {
		writeJSONError(w, http.StatusNotFound, "no figure")
		return
	}
	dst := thumbCachePath(real, src)
	if dst == "" {
		writeJSONError(w, http.StatusNotFound, "no figure")
		return
	}
	thumbGenMu.Lock()
	if _, err := os.Stat(dst); err != nil {
		err = buildThumb(src, dst)
		if err != nil {
			thumbGenMu.Unlock()
			writeJSONError(w, http.StatusNotFound, "no figure")
			return
		}
	}
	thumbGenMu.Unlock()
	w.Header().Set("Content-Type", "image/png")
	w.Header().Set("Cache-Control", "private, max-age=300")
	http.ServeFile(w, r, dst)
}
