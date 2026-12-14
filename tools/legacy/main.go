// Command legacy exports an offline, encrypted Vela v1 application database.
// Run in this module with VELA_DATA_KEY set to the original 64 hex digits:
//
//	go run . -in /offline/v1.db -out /offline/v1.sio
package main

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/minio/sio"
	bolt "go.etcd.io/bbolt"
)

func main() {
	in := flag.String("in", "", "offline secure Vela v1 bbolt file")
	out := flag.String("out", "", "new encrypted archive for vela -import-v1")
	flag.Parse()
	if *in == "" || *out == "" || flag.NArg() != 0 {
		flag.Usage()
		os.Exit(2)
	}
	key, err := hex.DecodeString(os.Getenv("VELA_DATA_KEY"))
	if err != nil {
		key = nil
	}
	if err := exportFile(*in, *out, key); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

var errSource = errors.New("invalid or incomplete secure Vela v1 database, or incorrect key")

// Publish only a finished archive. Link fails if the destination exists,
// including when it names the source through a symlink or another hard link.
func exportFile(src, dst string, key []byte) error {
	if len(key) != 32 || bytes.Equal(key, make([]byte, 32)) {
		return errors.New("VELA_DATA_KEY must contain a nonzero 32-byte key encoded as hex")
	}
	db, err := bolt.Open(src, 0600, &bolt.Options{ReadOnly: true, Timeout: time.Second})
	if err != nil {
		return errors.New("cannot open offline v1 database read-only")
	}
	defer db.Close()
	f, err := os.CreateTemp(filepath.Dir(dst), ".vela-v1-*")
	if err != nil {
		return errors.New("cannot create temporary archive")
	}
	defer os.Remove(f.Name())
	defer f.Close()
	if err = db.View(func(tx *bolt.Tx) error { return export(tx, key, f) }); err != nil {
		return err
	}
	if f.Sync() != nil || f.Close() != nil || os.Link(f.Name(), dst) != nil {
		return errors.New("cannot publish archive, use a new path on a filesystem supporting hard links")
	}
	return nil
}

// Wire format shared with migrations.go. Only authenticated application data
// crosses the module boundary. Raft indices and cluster identity stay behind.
const magic = "vela/legacy/secure/v1\n"

func archiveCipher(key []byte) sio.Config {
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(magic))
	return sio.Config{Key: mac.Sum(nil), MinVersion: sio.Version20, MaxVersion: sio.Version20, CipherSuites: []byte{sio.AES_GCM}}
}

type source struct {
	tx   *bolt.Tx
	seal cipher.AEAD
	w    io.Writer
}

func (s source) bucket(name string) *bolt.Bucket { return s.tx.Bucket([]byte(name)) }

func export(tx *bolt.Tx, key []byte, dst io.Writer) error {
	var broken bool
	for range tx.Check() {
		broken = true // drain the check goroutine before ending the transaction
	}
	if broken || tx.Bucket([]byte("mode:demo")) != nil {
		return errSource
	}
	for _, name := range []string{"mode:secure", "system", "spaces", "space-details", "revisions", "bodies", "audit", "heads", "gray", "proposals", "events", "access"} {
		b := tx.Bucket([]byte(name))
		if b == nil || b.Stats().BucketN != 1 {
			return errSource
		}
	}
	mark := sha256.Sum256(append([]byte("vela/key-check/v1/"), key...))
	if !hmac.Equal(tx.Bucket([]byte("system")).Get([]byte("body-key")), mark[:]) {
		return errSource
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return errSource
	}
	seal, err := cipher.NewGCM(block)
	if err != nil {
		return errSource
	}
	w, err := sio.EncryptWriter(struct{ io.Writer }{dst}, archiveCipher(key))
	if err != nil {
		return err
	}
	s := source{tx, seal, w}
	if err = s.write(); err != nil {
		return err
	}
	return w.Close()
}

func (s source) write() error {
	if _, err := io.WriteString(s.w, magic); err != nil {
		return err
	}
	seq := [4]uint64{s.bucket("system").Sequence(), s.bucket("audit").Sequence(), s.bucket("proposals").Sequence(), s.bucket("events").Sequence()}
	if err := binary.Write(s.w, binary.BigEndian, seq); err != nil {
		return err
	}
	for _, fn := range []func() error{s.spaces, s.history, s.releases, s.events, s.access} {
		if err := fn(); err != nil {
			return err
		}
	}
	return s.row('!', nil, nil)
}

// Each row has a tag and two big-endian byte lengths. The limit covers v1's
// 1 MiB content even after JSON escaping inside a gray release or proposal.
func (s source) row(kind byte, a, b []byte) error {
	if len(a)+len(b) > 8<<20 {
		return errSource
	}
	header := binary.BigEndian.AppendUint32([]byte{kind}, uint32(len(a)))
	header = binary.BigEndian.AppendUint32(header, uint32(len(b)))
	for _, field := range [][]byte{header, a, b} {
		if _, err := s.w.Write(field); err != nil {
			return err
		}
	}
	return nil
}
