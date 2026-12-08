// Command bwf-extract unpacks one program from a restic release file, for
// scripts/release.sh (contracts §27.12): the build images need no bzip2
// or unzip.
//
//	bwf-extract -o OUT FILE.bz2          decompress a bzip2 file
//	bwf-extract -o OUT -member NAME FILE.zip
//	                                     copy one member of a zip archive
//
// OUT is written with mode 0755. The release script compares FILE with
// the pinned checksum before; this program only unpacks. It reads FILE
// and writes OUT, nothing else.
package main

import (
	"archive/zip"
	"compress/bzip2"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
)

// maxSize bounds the unpacked program (restic is about 30 MB).
const maxSize = 512 << 20

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "bwf-extract:", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	fs := flag.NewFlagSet("bwf-extract", flag.ContinueOnError)
	out := fs.String("o", "", "the program to write")
	member := fs.String("member", "", "the zip member to copy")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 1 || *out == "" {
		return errors.New("usage: bwf-extract -o OUT FILE.bz2 | bwf-extract -o OUT -member NAME FILE.zip")
	}
	in := fs.Arg(0)
	var r io.Reader
	switch {
	case strings.HasSuffix(in, ".bz2") && *member == "":
		f, err := os.Open(in)
		if err != nil {
			return err
		}
		defer f.Close()
		r = bzip2.NewReader(f)
	case strings.HasSuffix(in, ".zip") && *member != "":
		zr, err := zip.OpenReader(in)
		if err != nil {
			return err
		}
		defer zr.Close()
		f, err := zr.Open(*member)
		if err != nil {
			return fmt.Errorf("%s: %w", in, err)
		}
		defer f.Close()
		r = f
	default:
		return errors.New("give a .bz2 file, or a .zip file with -member")
	}
	w, err := os.OpenFile(*out, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o755)
	if err != nil {
		return err
	}
	n, err := io.Copy(w, io.LimitReader(r, maxSize+1))
	if cerr := w.Close(); err == nil {
		err = cerr
	}
	if err == nil && n > maxSize {
		err = fmt.Errorf("%s unpacks to more than %d bytes", in, maxSize)
	}
	if err != nil {
		os.Remove(*out)
		return err
	}
	return os.Chmod(*out, 0o755)
}
