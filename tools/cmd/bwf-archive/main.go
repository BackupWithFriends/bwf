// Command bwf-archive writes a deterministic tar.gz or zip archive of a
// directory, for scripts/release.sh (contracts §27.9). The bytes depend
// only on the files' names, contents and executable bits, and on the
// given time: not on the host's tar or zip, its user names, the umask or
// the files' own times.
//
//	bwf-archive -format tar.gz|zip -o OUT -prefix TOPDIR -mtime EPOCH SRCDIR
//
// Every file and directory under SRCDIR goes into the archive under
// TOPDIR/, sorted by name. Directories are 0755, files with any
// executable bit 0755, other files 0644; owner and group 0 with empty
// names; the modification time is EPOCH (seconds since 1970, usually
// SOURCE_DATE_EPOCH). tar: USTAR (PAX only when a name needs it), gzip
// level 9 with no name and no time. zip: every file deflated (level 9),
// no extended timestamp field, the Unix mode in the external attributes.
// Symbolic links and other special files are refused.
//
// It never reads or writes anything but SRCDIR and OUT.
package main

import (
	"archive/tar"
	"archive/zip"
	"compress/flate"
	"compress/gzip"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "bwf-archive:", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	fs := flag.NewFlagSet("bwf-archive", flag.ContinueOnError)
	format := fs.String("format", "", "tar.gz or zip")
	out := fs.String("o", "", "the archive to write")
	prefix := fs.String("prefix", "", "the archive's top directory")
	mtime := fs.Int64("mtime", -1, "modification time of every entry, seconds since 1970")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 1 || *out == "" || *prefix == "" || *mtime < 0 {
		return errors.New("usage: bwf-archive -format tar.gz|zip -o OUT -prefix TOPDIR -mtime EPOCH SRCDIR")
	}
	if strings.ContainsAny(*prefix, `/\`) || *prefix == "." || *prefix == ".." {
		return fmt.Errorf("-prefix %q must be one plain directory name", *prefix)
	}
	entries, err := collect(fs.Arg(0), *prefix)
	if err != nil {
		return err
	}
	t := time.Unix(*mtime, 0).UTC()
	f, err := os.Create(*out)
	if err != nil {
		return err
	}
	switch *format {
	case "tar.gz":
		err = writeTarGz(f, entries, t)
	case "zip":
		err = writeZip(f, entries, t)
	default:
		err = fmt.Errorf("unknown -format %q: use tar.gz or zip", *format)
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		os.Remove(*out)
	}
	return err
}

// entry is one archive member.
type entry struct {
	name string // slash-separated, under the prefix; directories end in "/"
	src  string // the file on disk; "" for a directory
	mode int64  // 0755 or 0644
}

// collect lists SRCDIR's tree as entries under prefix, sorted by name.
func collect(src, prefix string) ([]entry, error) {
	list := []entry{{name: prefix + "/", mode: 0o755}}
	err := filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, p)
		if err != nil {
			return err
		}
		if rel == "." {
			return nil
		}
		name := path.Join(prefix, filepath.ToSlash(rel))
		switch {
		case d.IsDir():
			list = append(list, entry{name: name + "/", mode: 0o755})
		case d.Type().IsRegular():
			fi, err := d.Info()
			if err != nil {
				return err
			}
			mode := int64(0o644)
			if fi.Mode().Perm()&0o111 != 0 {
				mode = 0o755
			}
			list = append(list, entry{name: name, src: p, mode: mode})
		default:
			return fmt.Errorf("%s is not a regular file or directory", p)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	sort.Slice(list, func(i, j int) bool { return list[i].name < list[j].name })
	return list, nil
}

// writeTarGz writes the entries as a gzip-compressed tar.
func writeTarGz(w io.Writer, entries []entry, t time.Time) error {
	gz, err := gzip.NewWriterLevel(w, gzip.BestCompression)
	if err != nil {
		return err
	}
	// No name, no time, OS "unknown": the header depends on nothing.
	gz.Header = gzip.Header{OS: 255}
	tw := tar.NewWriter(gz)
	for _, e := range entries {
		h := &tar.Header{
			Name:    e.name,
			Mode:    e.mode,
			ModTime: t,
			Format:  tar.FormatUSTAR,
		}
		if len(e.name) > 100 { // too long for USTAR's split name fields in general
			h.Format = tar.FormatPAX
		}
		if e.src == "" {
			h.Typeflag = tar.TypeDir
		} else {
			fi, err := os.Stat(e.src)
			if err != nil {
				return err
			}
			h.Typeflag = tar.TypeReg
			h.Size = fi.Size()
		}
		if err := tw.WriteHeader(h); err != nil {
			return fmt.Errorf("%s: %w", e.name, err)
		}
		if e.src != "" {
			if err := copyFile(tw, e.src); err != nil {
				return err
			}
		}
	}
	if err := tw.Close(); err != nil {
		return err
	}
	return gz.Close()
}

// writeZip writes the entries as a zip archive.
func writeZip(w io.Writer, entries []entry, t time.Time) error {
	zw := zip.NewWriter(w)
	zw.RegisterCompressor(zip.Deflate, func(out io.Writer) (io.WriteCloser, error) {
		return flate.NewWriter(out, flate.BestCompression)
	})
	date, clock := msDosTime(t)
	for _, e := range entries {
		h := &zip.FileHeader{Name: e.name, Method: zip.Deflate}
		// The MS-DOS time fields only: setting Modified would add the
		// extended timestamp field.
		h.ModifiedDate, h.ModifiedTime = date, clock
		mode := fs.FileMode(e.mode)
		if e.src == "" {
			mode |= fs.ModeDir
			h.Method = zip.Store
		}
		h.SetMode(mode)
		fw, err := zw.CreateHeader(h)
		if err != nil {
			return fmt.Errorf("%s: %w", e.name, err)
		}
		if e.src != "" {
			if err := copyFile(fw, e.src); err != nil {
				return err
			}
		}
	}
	return zw.Close()
}

// msDosTime is t (UTC) in the MS-DOS date and time fields (2-second
// resolution; years before 1980 become 1980).
func msDosTime(t time.Time) (date, clock uint16) {
	if t.Year() < 1980 {
		t = time.Date(1980, 1, 1, 0, 0, 0, 0, time.UTC)
	}
	date = uint16(t.Day() + int(t.Month())<<5 + (t.Year()-1980)<<9)
	clock = uint16(t.Second()/2 + t.Minute()<<5 + t.Hour()<<11)
	return date, clock
}

func copyFile(w io.Writer, p string) error {
	f, err := os.Open(p)
	if err != nil {
		return err
	}
	defer f.Close()
	_, err = io.Copy(w, f)
	return err
}
