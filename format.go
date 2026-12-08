package main

// The .hop file format:
//
//	DISHOP/1\n
//	<header JSON on one line>\n
//	<payload>
//
// The payload is a tar archive compressed with zstd. When the header says
// "encrypted", the compressed stream is additionally encrypted with age using
// a passphrase (scrypt). The header is never encrypted, so "dishop info
// --header" works without the passphrase; it holds no secrets.
//
// Archive layout:
//
//	manifest.json      always the first entry
//	home/<path>        files relative to the user's home directory
//	system/<path>      files relative to / (etc/..., var/lib/...)

import (
	"archive/tar"
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"filippo.io/age"
	"github.com/klauspost/compress/zstd"
)

const (
	hopMagic    = "DISHOP/1"
	hopFormat   = 1
	manifestTar = "manifest.json"
)

// Header is the plain-text part of a .hop file.
type Header struct {
	Format      int       `json:"format"`
	Dishop      string    `json:"dishop"`
	Created     time.Time `json:"created"`
	Hostname    string    `json:"hostname"`
	User        string    `json:"user"`
	Distro      string    `json:"distro"`
	Encrypted   bool      `json:"encrypted"`
	Compression string    `json:"compression"`
	Sections    []string  `json:"sections"`
	Files       int       `json:"files"`
	RawSize     int64     `json:"raw_size"`
}

type hopWriter struct {
	f   *os.File
	buf *bufio.Writer
	enc io.WriteCloser // nil when not encrypted
	zw  *zstd.Encoder
	tw  *tar.Writer
}

// createHop creates a new .hop file and writes its header. The file is
// created with mode 0600 because it may contain secrets.
func createHop(path string, h Header, pass string, level zstd.EncoderLevel) (*hopWriter, error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return nil, err
	}
	w := &hopWriter{f: f, buf: bufio.NewWriterSize(f, 1<<20)}
	hj, err := json.Marshal(h)
	if err != nil {
		w.abort()
		return nil, err
	}
	if _, err := fmt.Fprintf(w.buf, "%s\n%s\n", hopMagic, hj); err != nil {
		w.abort()
		return nil, err
	}
	var dst io.Writer = w.buf
	if h.Encrypted {
		rcp, err := age.NewScryptRecipient(pass)
		if err != nil {
			w.abort()
			return nil, err
		}
		if w.enc, err = age.Encrypt(w.buf, rcp); err != nil {
			w.abort()
			return nil, err
		}
		dst = w.enc
	}
	if w.zw, err = zstd.NewWriter(dst, zstd.WithEncoderLevel(level)); err != nil {
		w.abort()
		return nil, err
	}
	w.tw = tar.NewWriter(w.zw)
	return w, nil
}

// Close flushes every layer and closes the file.
func (w *hopWriter) Close() error {
	errs := []error{w.tw.Close(), w.zw.Close()}
	if w.enc != nil {
		errs = append(errs, w.enc.Close())
	}
	errs = append(errs, w.buf.Flush(), w.f.Sync(), w.f.Close())
	return errors.Join(errs...)
}

// abort closes and deletes a partly written file.
func (w *hopWriter) abort() {
	w.f.Close()
	os.Remove(w.f.Name())
}

// readHopHeader reads only the plain-text header.
func readHopHeader(path string) (Header, error) {
	f, err := os.Open(path)
	if err != nil {
		return Header{}, err
	}
	defer f.Close()
	h, _, err := parseHeader(bufio.NewReader(f))
	return h, err
}

func parseHeader(r *bufio.Reader) (Header, *bufio.Reader, error) {
	var h Header
	magic, err := r.ReadString('\n')
	if err != nil || strings.TrimSpace(magic) != hopMagic {
		return h, nil, errors.New("not a .hop file (bad magic)")
	}
	line, err := r.ReadSlice('\n')
	if err != nil {
		return h, nil, fmt.Errorf("damaged .hop header: %w", err)
	}
	if err := json.Unmarshal(line, &h); err != nil {
		return h, nil, fmt.Errorf("damaged .hop header: %w", err)
	}
	if h.Format > hopFormat {
		return h, nil, fmt.Errorf("this .hop was made by a newer dishop (format %d); please update dishop", h.Format)
	}
	return h, r, nil
}

type hopReader struct {
	Header Header
	f      *os.File
	zr     *zstd.Decoder
	tr     *tar.Reader
}

// openHop opens a .hop file for reading its archive. pass is used only when
// the file is encrypted.
func openHop(path, pass string) (*hopReader, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	h, br, err := parseHeader(bufio.NewReaderSize(f, 1<<20))
	if err != nil {
		f.Close()
		return nil, err
	}
	var src io.Reader = br
	if h.Encrypted {
		id, err := age.NewScryptIdentity(pass)
		if err != nil {
			f.Close()
			return nil, err
		}
		dec, err := age.Decrypt(br, id)
		if err != nil {
			f.Close()
			var noMatch *age.NoIdentityMatchError
			if errors.As(err, &noMatch) {
				return nil, errors.New("wrong passphrase")
			}
			return nil, fmt.Errorf("cannot decrypt: %w", err)
		}
		src = dec
	}
	zr, err := zstd.NewReader(src)
	if err != nil {
		f.Close()
		return nil, err
	}
	return &hopReader{Header: h, f: f, zr: zr, tr: tar.NewReader(zr)}, nil
}

func (r *hopReader) Close() error {
	r.zr.Close()
	return r.f.Close()
}

// readManifest opens the archive and decodes its first entry.
func readManifest(path, pass string) (*Manifest, error) {
	r, err := openHop(path, pass)
	if err != nil {
		return nil, err
	}
	defer r.Close()
	hdr, err := r.tr.Next()
	if err != nil {
		return nil, fmt.Errorf("damaged .hop archive: %w", err)
	}
	if hdr.Name != manifestTar {
		return nil, errors.New("damaged .hop archive: manifest is missing")
	}
	var m Manifest
	if err := json.NewDecoder(r.tr).Decode(&m); err != nil {
		return nil, fmt.Errorf("damaged manifest: %w", err)
	}
	return &m, nil
}

// passphraseFor asks for the passphrase when the header says the file is encrypted.
func passphraseFor(h Header) (string, error) {
	if !h.Encrypted {
		return "", nil
	}
	return readPassphrase(false)
}
