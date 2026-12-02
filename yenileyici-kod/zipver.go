package main

import (
	"archive/zip"
	"encoding/json"
	"io"
)

func zipVersion(p string) string {
	zr, err := zip.OpenReader(p)
	if err != nil {
		return "0"
	}
	defer zr.Close()
	for _, f := range zr.File {
		if f.Name == "manifest.json" {
			rc, err := f.Open()
			if err != nil {
				return "0"
			}
			b, _ := io.ReadAll(rc)
			rc.Close()
			var m struct{ Version string }
			if json.Unmarshal(stripBOM(b), &m) == nil {
				return m.Version
			}
		}
	}
	return "0"
}
