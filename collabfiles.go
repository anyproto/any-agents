package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// Keep the checked descriptors until the command ends. A build may
// replace the file at the same path while we create or join the collab.
type attachments []*os.File

func (files *attachments) register(fs *flag.FlagSet) {
	fs.Func("attach", "attach one regular file to this collab (repeatable)", func(path string) error {
		if len(*files) >= 32 {
			return fmt.Errorf("a chat message takes at most 32 files")
		}
		info, err := os.Lstat(path)
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("%q must be a regular file", path)
		}
		f, err := os.Open(path)
		if err != nil {
			return err
		}
		if opened, err := f.Stat(); err != nil || !os.SameFile(info, opened) {
			f.Close()
			return fmt.Errorf("%q changed while opening", path)
		}
		*files = append(*files, f)
		return nil
	})
}

func (files attachments) close() {
	for _, f := range files {
		f.Close()
	}
}

// A positional file supplies the indexed body. Catch a common mistake
// before reading a large log or posting it in both places.
func (files attachments) checkBody(src string) error {
	if len(files) == 0 || src == "-" {
		return nil
	}
	if info, err := os.Stat(src); err == nil {
		for _, f := range files {
			if fi, err := f.Stat(); err == nil && os.SameFile(info, fi) {
				return fmt.Errorf("%q is also an attachment. Use a short summary for the post", src)
			}
		}
	}
	return nil
}

func (files attachments) upload(c *Client, sp *Space, id string) ([]map[string]any, error) {
	var cards []map[string]any
	for _, f := range files {
		info, err := f.Stat()
		if err != nil {
			return cards, err
		}
		// Stop at the current end even if the test runner keeps writing.
		fid, err := c.attachReader(sp.Id, id, filepath.Base(f.Name()), io.NewSectionReader(f, 0, info.Size()))
		if err != nil {
			return cards, fmt.Errorf("upload %q: %w", f.Name(), err)
		}
		cards = append(cards, map[string]any{"type": "file", "link": fileLink(sp.Id, fid)})
	}
	return cards, nil
}

// The server lists metadata separately from chat. Never follow a URL
// supplied by another member or fetch a file from a different object.
func objectFiles(c *Client, space, id string) ([]FileInfo, error) {
	all, err := c.fileList(space, id)
	if err != nil {
		return nil, err
	}
	files := all[:0]
	for _, f := range all {
		if f.ObjectId == id && f.FileId != "" {
			files = append(files, f)
		}
	}
	return files, nil
}

func fileLabel(f FileInfo) string {
	return fmt.Sprintf("%q (%d B) %s", oneLine(plainText(f.Name)), f.Size, oneLine(plainText(f.FileId)))
}

func collabFileCmd(c *Client, st *State, verb string, args []string) error {
	var output string
	var timeout time.Duration
	fs, pos := parseArgs("collab "+verb, args, func(fs *flag.FlagSet) {
		spaceFlag(fs)
		if verb == "get" {
			fs.StringVar(&output, "o", "", "new output path")
			fs.DurationVar(&timeout, "timeout", defaultRequestTimeout, "time limit for the full download (e.g. 5m)")
		}
	})
	if verb == "files" && len(pos) != 1 {
		return fmt.Errorf("usage: collab files <collab>")
	}
	if verb == "get" && (len(pos) != 2 || pos[1] == "" || output == "" || output == "-") {
		return fmt.Errorf("usage: collab get <collab> <filename|file-id> -o <new path> [--timeout D]")
	}
	if verb == "get" && timeout <= 0 {
		return fmt.Errorf("--timeout must be positive (e.g. 5m)")
	}
	sp, id, err := resolveCollab(c, st, pos[0], fs.Lookup("space").Value.String(), false)
	if err != nil {
		return err
	}
	row, err := c.GetObject(sp.Id, id)
	if err != nil {
		return err
	}
	if !sp.has("collab") || !sp.isA(row, "collab") {
		return fmt.Errorf("%s is not a collab", id)
	}
	files, err := objectFiles(c, sp.Id, id)
	if err != nil {
		return err
	}
	if verb == "files" {
		for _, f := range files {
			if f.VariantOf == "" {
				fmt.Println(fileLabel(f))
			}
		}
		return nil
	}
	f, err := resolveCollabFile(files, pos[1])
	if err != nil {
		return err
	}
	err = saveCollabFile(boundedClient(c, timeout), sp.Id, f, output)
	if errors.Is(err, context.DeadlineExceeded) {
		return fmt.Errorf("download timed out after %s, retry with a longer --timeout: %w", timeout, err)
	}
	return err
}

// An exact ID stays usable even if someone uploads a file named after it.
func resolveCollabFile(files []FileInfo, ref string) (FileInfo, error) {
	var match FileInfo
	var ids []string
	for _, f := range files {
		if f.FileId == ref {
			return f, nil
		}
		if f.VariantOf == "" && f.Name == ref {
			match = f
			ids = append(ids, oneLine(plainText(f.FileId)))
		}
	}
	switch len(ids) {
	case 0:
		return FileInfo{}, fmt.Errorf("no file %q on this collab yet (check collab files after sync)", ref)
	case 1:
		return match, nil
	default:
		slices.Sort(ids)
		return FileInfo{}, fmt.Errorf("ambiguous filename %q, use a file ID from collab files (%s)", ref, strings.Join(ids, ", "))
	}
}

// Publish only complete downloads. Link installs the file without
// clobbering a path that appeared during the transfer.
func saveCollabFile(c *Client, space string, f FileInfo, path string) error {
	if _, err := os.Lstat(path); err == nil {
		return &os.PathError{Op: "create", Path: path, Err: os.ErrExist}
	} else if !os.IsNotExist(err) {
		return err
	}
	dst, err := os.CreateTemp(filepath.Dir(path), ".collab-download-*")
	if err != nil {
		return err
	}
	defer os.Remove(dst.Name())
	err = c.downloadTo(space, f.FileId, dst)
	if err == nil {
		if info, e := dst.Stat(); e != nil {
			err = e
		} else if info.Size() != f.Size {
			err = fmt.Errorf("incomplete download: received %d of %d bytes", info.Size(), f.Size)
		}
	}
	if closeErr := dst.Close(); err == nil {
		err = closeErr
	}
	if isCode(err, "file.not_available") {
		return fmt.Errorf("file is still syncing, try again later: %w", err)
	}
	if err != nil {
		return err
	}
	return os.Link(dst.Name(), path)
}

// Resolve at most one metadata listing for a batch. Keep displaying the
// message if the file row has not reached this device yet.
func fileLabels(c *Client, sp *Space, id string, groups ...[]map[string]any) map[string]string {
	labels := make(map[string]string)
	for _, msgs := range groups {
		for _, m := range msgs {
			for _, link := range fileCards(m) {
				fid, ok := strings.CutPrefix(link, fileLink(sp.Id, ""))
				if ok && fid != "" && len(fid) <= 128 && fileSafe(fid) == fid {
					labels[link] = "(metadata unavailable, check collab files) " + fid
				}
			}
		}
	}
	if len(labels) > 0 {
		files, _ := objectFiles(quickClient(c), sp.Id, id)
		for _, f := range files {
			if link := fileLink(sp.Id, f.FileId); labels[link] != "" {
				labels[link] = fileLabel(f)
			}
		}
	}
	return labels
}

func fileCards(m map[string]any) []string {
	atts, _ := m["attachments"].(map[string]any)
	var keys []string
	for k, a := range atts {
		card, _ := a.(map[string]any)
		link, _ := card["link"].(string)
		if strings.HasPrefix(link, "any://f/") {
			keys = append(keys, k)
		}
	}
	slices.Sort(keys)
	var links []string
	for _, k := range keys {
		links = append(links, atts[k].(map[string]any)["link"].(string))
	}
	return links
}
