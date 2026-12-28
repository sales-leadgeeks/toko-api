// Package mediafixture provides images and an image storage for tests. It is
// imported only from _test.go files.
package mediafixture

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"sync"
)

// Storage keeps files in memory.
type Storage struct {
	mu    sync.Mutex
	Files map[string][]byte
	// Fail makes every call an error.
	Fail bool
}

// Put implements media.Storage.
func (s *Storage) Put(_ context.Context, key, _ string, body []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.Fail {
		return errors.New("storage is down")
	}
	if s.Files == nil {
		s.Files = map[string][]byte{}
	}
	s.Files[key] = body
	return nil
}

// Delete implements media.Storage.
func (s *Storage) Delete(_ context.Context, key string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.Fail {
		return errors.New("storage is down")
	}
	delete(s.Files, key)
	return nil
}

// URL implements media.Storage.
func (s *Storage) URL(key string) string { return "https://cdn.example.test/" + key }

// Len is the number of stored files.
func (s *Storage) Len() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.Files)
}

// Picture draws an image whose upper left quarter is red and whose rest is blue.
func Picture(width, height int) *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, width, height))
	for y := range height {
		for x := range width {
			c := color.RGBA{B: 255, A: 255}
			if x < width/2 && y < height/2 {
				c = color.RGBA{R: 255, A: 255}
			}
			img.SetRGBA(x, y, c)
		}
	}
	return img
}

// JPEG encodes Picture.
func JPEG(width, height int) []byte {
	var out bytes.Buffer
	_ = jpeg.Encode(&out, Picture(width, height), nil)
	return out.Bytes()
}

// PNG encodes Picture with a transparent corner.
func PNG(width, height int) []byte {
	img := Picture(width, height)
	img.SetRGBA(width-1, height-1, color.RGBA{})
	var out bytes.Buffer
	_ = png.Encode(&out, img)
	return out.Bytes()
}
