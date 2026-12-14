// Package torrentfile parses .torrent files (info hash, name, file list).
package torrentfile

import (
	"bytes"
	"strings"

	"github.com/anacrolix/torrent/metainfo"
)

// File is one file in a torrent.
type File struct {
	Name   string
	Path   string
	Length int64
	Offset int64
}

// Details is the parsed content of a .torrent file.
type Details struct {
	InfoHash string
	Name     string
	Files    []File
}

// Parse mirrors parseTorrentBuffer in the TS server (@ctrl/torrent-file, v1 layout).
func Parse(b []byte) (*Details, error) {
	mi, err := metainfo.Load(bytes.NewReader(b))
	if err != nil {
		return nil, err
	}
	info, err := mi.UnmarshalInfo()
	if err != nil {
		return nil, err
	}
	name := info.Name
	if info.NameUtf8 != "" {
		name = info.NameUtf8
	}
	d := &Details{
		InfoHash: strings.ToLower(mi.HashInfoBytes().HexString()),
		Name:     name,
		Files:    []File{},
	}
	if len(info.Files) == 0 {
		d.Files = append(d.Files, File{Name: name, Path: name, Length: info.Length})
		return d, nil
	}
	var offset int64
	for _, f := range info.Files {
		elems := f.Path
		if len(f.PathUtf8) > 0 {
			elems = f.PathUtf8
		}
		parts := append([]string{name}, elems...)
		d.Files = append(d.Files, File{
			Name:   parts[len(parts)-1],
			Path:   strings.Join(parts, "/"),
			Length: f.Length,
			Offset: offset,
		})
		offset += f.Length
	}
	return d, nil
}
