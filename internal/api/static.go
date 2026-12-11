package api

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"io/fs"
	"net/http"
	"path"
	"reflect"
	"strconv"
	"strings"
	"time"
)

// contentTypes match what the original static server sent for the dashboard files.
var contentTypes = map[string]string{
	".html":        "text/html; charset=utf-8",
	".css":         "text/css; charset=utf-8",
	".js":          "application/javascript; charset=utf-8",
	".json":        "application/json; charset=utf-8",
	".webmanifest": "application/manifest+json",
	".svg":         "image/svg+xml",
	".png":         "image/png",
	".ico":         "image/x-icon",
}

type staticFile struct {
	data        []byte
	etag        string
	contentType string
}

// staticFiles is the dashboard, read once at startup.
type staticFiles struct {
	files map[string]staticFile
}

func newStaticFiles(fsys fs.FS) (*staticFiles, error) {
	sf := &staticFiles{files: map[string]staticFile{}}
	err := fs.WalkDir(fsys, ".", func(name string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		data, err := fs.ReadFile(fsys, name)
		if err != nil {
			return err
		}
		sum := sha256.Sum256(data)
		ct := contentTypes[strings.ToLower(path.Ext(name))]
		if ct == "" {
			ct = http.DetectContentType(data)
		}
		sf.files[name] = staticFile{
			data:        data,
			etag:        `W/"` + strconv.FormatInt(int64(len(data)), 16) + "-" + hex.EncodeToString(sum[:6]) + `"`,
			contentType: ct,
		}
		return nil
	})
	return sf, err
}

// serve writes the file at name (relative to the dashboard root; "" and names ending in
// "/" mean index.html). It reports false when there is no such file.
func (sf *staticFiles) serve(w http.ResponseWriter, r *http.Request, name string) bool {
	if name == "" || strings.HasSuffix(name, "/") {
		name += "index.html"
	}
	f, ok := sf.files[name]
	if !ok {
		return false
	}
	h := w.Header()
	h.Set("Content-Type", f.contentType)
	h.Set("Cache-Control", "public, max-age=0")
	h.Set("Accept-Ranges", "bytes")
	h.Set("ETag", f.etag)
	http.ServeContent(w, r, name, time.Time{}, bytes.NewReader(f.data))
	return true
}

// fillNilSlices returns v with every nil slice reachable through structs, pointers,
// slices and maps replaced by an empty one, so JSON lists encode as [] and never null.
func fillNilSlices(v any) any {
	if v == nil {
		return nil
	}
	rv := reflect.ValueOf(v)
	cp := reflect.New(rv.Type()).Elem()
	cp.Set(rv)
	fill(cp)
	return cp.Interface()
}

func fill(v reflect.Value) {
	switch v.Kind() {
	case reflect.Pointer:
		if v.IsNil() {
			return
		}
		elem := reflect.New(v.Elem().Type())
		elem.Elem().Set(v.Elem())
		fill(elem.Elem())
		v.Set(elem)
	case reflect.Struct:
		for i := 0; i < v.NumField(); i++ {
			if f := v.Field(i); f.CanSet() {
				fill(f)
			}
		}
	case reflect.Slice:
		if v.IsNil() {
			if v.Type().Elem().Kind() != reflect.Uint8 {
				v.Set(reflect.MakeSlice(v.Type(), 0, 0))
			}
			return
		}
		cp := reflect.MakeSlice(v.Type(), v.Len(), v.Len())
		reflect.Copy(cp, v)
		for i := 0; i < cp.Len(); i++ {
			fill(cp.Index(i))
		}
		v.Set(cp)
	case reflect.Map:
		if v.IsNil() {
			return
		}
		cp := reflect.MakeMapWithSize(v.Type(), v.Len())
		iter := v.MapRange()
		for iter.Next() {
			val := reflect.New(iter.Value().Type()).Elem()
			val.Set(iter.Value())
			fill(val)
			cp.SetMapIndex(iter.Key(), val)
		}
		v.Set(cp)
	case reflect.Interface:
		if v.IsNil() {
			return
		}
		inner := reflect.New(v.Elem().Type()).Elem()
		inner.Set(v.Elem())
		fill(inner)
		v.Set(inner)
	}
}
