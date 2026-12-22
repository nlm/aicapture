package bundledtls

import (
	"bytes"
	"encoding/binary"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

// program assembles a small image with error-reporting functions like those
// of the real libraries.
type program struct {
	pie     bool
	strings []byte
	code    []byte
}

const (
	stringBase = 0x10000
	codeBase   = 0x40000
	codeOffset = 0x3000 // file offset of the code
)

func (p *program) str(s string) uint64 {
	addr := stringBase + uint64(len(p.strings))
	p.strings = append(p.strings, s+"\x00"...)
	return addr
}

func (p *program) put32(v uint32) { p.code = binary.LittleEndian.AppendUint32(p.code, v) }

// fn adds a function that reports the given reasons and then calls others. It
// returns the function's file offset.
func (p *program) fn(source uint64, reasons []uint32, calls ...uint64) uint64 {
	for len(p.code)%16 != 0 || len(p.code) == 0 {
		p.code = append(p.code, 0xcc)
	}
	start := uint64(len(p.code))
	p.code = append(p.code, prologue...)
	for i, reason := range reasons {
		if p.pie {
			p.code = append(p.code, 0x48, 0x8d, 0x0d) // lea source(%rip), %rcx
			p.put32(uint32(source - (codeBase + uint64(len(p.code)) + 4)))
		} else {
			p.code = append(p.code, 0xb9) // mov $source, %ecx
			p.put32(uint32(source))
		}
		p.code = append(p.code, 0x31, 0xf6, 0xba) // xor %esi, %esi; mov $reason, %edx
		p.put32(reason)
		p.code = append(p.code, 0x41, 0xb8) // mov $line, %r8d
		p.put32(uint32(100 + i))
	}
	for _, c := range calls {
		p.code = append(p.code, 0xe8)
		p.put32(uint32(c - codeOffset - uint64(len(p.code)) - 4))
	}
	p.code = append(p.code, 0x5d, 0xc3, 0xcc) // pop %rbp; ret; int3
	return codeOffset + start
}

func (p *program) segments() []segment {
	return []segment{
		{addr: stringBase, offset: 0x1000, data: p.strings},
		{addr: codeBase, offset: codeOffset, data: p.code, exec: true},
	}
}

func (p *program) locate(t *testing.T, want ...Target) {
	t.Helper()
	got, err := locate(p.segments())
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != len(want) || got[0] != want[0] {
		t.Fatalf("got %+v, want %+v", got, want)
	}
}

func TestLocateBoringSSL(t *testing.T) {
	for name, pie := range map[string]bool{"fixed address": false, "relocatable": true} {
		t.Run(name, func(t *testing.T) {
			p := &program{pie: pie}
			src := p.str("../../vendor/boringssl/ssl/ssl_lib.cc")
			impl := p.fn(src, []uint32{226, 215})
			write := p.fn(src, []uint32{66, 226, 111, 215})
			p.fn(src, []uint32{66}) // also rejects QUIC, but doesn't read
			read := p.fn(src, []uint32{66}, impl)
			p.locate(t, Target{Library: BoringSSL, Read: read, Write: write})
		})
	}
}

func TestLocateAWSLC(t *testing.T) {
	p := &program{pie: true}
	src := p.str("/aws-lc/crypto/fipsmodule/cipher/aead.c")
	write := p.fn(src, []uint32{117, 103, 115})
	p.fn(src, []uint32{112, 115})
	read := p.fn(src, []uint32{101, 103, 115, 104})
	p.fn(src, []uint32{115, 104})
	p.locate(t, Target{Library: AWSLC, Read: read, Write: write})
}

func TestLocateRefusesToGuess(t *testing.T) {
	build := map[string]func(p *program, src uint64){
		"two readers": func(p *program, src uint64) {
			impl := p.fn(src, []uint32{226, 215})
			p.fn(src, []uint32{66, 226})
			p.fn(src, []uint32{66}, impl)
			p.fn(src, []uint32{66}, impl)
		},
		"no writer": func(p *program, src uint64) {
			impl := p.fn(src, []uint32{226, 215})
			p.fn(src, []uint32{66}, impl)
		},
	}
	for name, add := range build {
		t.Run(name, func(t *testing.T) {
			p := &program{}
			add(p, p.str("x/ssl/ssl_lib.cc"))
			if got, err := locate(p.segments()); !errors.Is(err, ErrNotFound) {
				t.Fatalf("got %+v, %v", got, err)
			}
		})
	}
}

func TestLocateWithoutLibrary(t *testing.T) {
	p := &program{}
	p.str("x/ssl/ssl_lib.cc") // mentioned, but not used by any code
	p.fn(p.str("other.cc"), []uint32{66})
	if _, err := locate(p.segments()); !errors.Is(err, ErrNoLibrary) {
		t.Fatalf("err = %v", err)
	}
	script := filepath.Join(t.TempDir(), "agent")
	if err := os.WriteFile(script, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := Locate(script); !errors.Is(err, ErrNoLibrary) {
		t.Fatalf("script: %v", err)
	}
}

// TestLocateInstalledAgents checks real programs, listed in
// AICAPTURE_AGENT_BINARIES and separated by colons.
func TestLocateInstalledAgents(t *testing.T) {
	list := os.Getenv("AICAPTURE_AGENT_BINARIES")
	if list == "" {
		t.Skip("set AICAPTURE_AGENT_BINARIES to run")
	}
	for _, path := range filepath.SplitList(list) {
		t.Run(filepath.Base(path), func(t *testing.T) {
			t.Parallel()
			targets, err := Locate(path)
			if err != nil {
				t.Fatal(err)
			}
			for _, target := range targets {
				t.Logf("%s read=%#x write=%#x", target.Library, target.Read, target.Write)
			}
		})
	}
}

func TestShrinkingFileIsAnError(t *testing.T) {
	path := filepath.Join(t.TempDir(), "program")
	if err := os.WriteFile(path, make([]byte, 1<<16), 0o755); err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	err = withMapping(f, 1<<16, func(data []byte) error {
		if err := os.Truncate(path, 0); err != nil {
			t.Fatal(err)
		}
		if data[1<<15] == 0 {
			t.Error("read data that is gone")
		}
		return nil
	})
	if err == nil {
		t.Fatal("no error")
	}
}

func TestCraftedProgramsAreGivenUp(t *testing.T) {
	names := bytes.Repeat([]byte("/ssl/ssl_lib.cc\x00"), 100000)
	if _, err := locate([]segment{{addr: 0x1000, data: names}, {addr: 0x10000000, exec: true, data: make([]byte, 1<<20)}}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("many names: %v", err)
	}
	if err := checkLayout(slices.Repeat([]segment{{data: names}}, 5000), len(names)); !errors.Is(err, ErrNotFound) {
		t.Fatalf("overlapping segments: %v", err)
	}
}

func TestHugeProgramsAreGivenUp(t *testing.T) {
	path := filepath.Join(t.TempDir(), "program")
	header := make([]byte, 64)
	copy(header, "\x7fELF\x02\x01\x01")
	header[16], header[18], header[20], header[52], header[54] = 2, 62, 1, 64, 56
	if err := os.WriteFile(path, header, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(path, maxProgramSize+1); err != nil { // takes no space
		t.Fatal(err)
	}
	if _, err := Locate(path); !errors.Is(err, ErrNotFound) {
		t.Fatalf("err = %v", err)
	}
}
