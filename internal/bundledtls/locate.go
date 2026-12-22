// Package bundledtls reads the TLS traffic of programs that carry their own
// TLS library without symbols, such as agents built with Bun or Rust.
package bundledtls

import (
	"bytes"
	"debug/elf"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"runtime/debug"
	"slices"

	"golang.org/x/arch/x86/x86asm"
	"golang.org/x/sys/unix"
)

// Library is a kind of TLS library that can be found inside a program.
type Library string

const (
	BoringSSL Library = "boringssl" // hooked at SSL_read and SSL_write
	AWSLC     Library = "aws-lc"    // hooked at EVP_AEAD_CTX_open and _seal
)

// Target is one copy of a TLS library inside a program. Read and Write are
// the file offsets of the functions that return and accept readable data.
type Target struct {
	Library Library
	Read    uint64
	Write   uint64
}

var (
	// ErrNoLibrary means the program has no TLS library that we know.
	ErrNoLibrary = errors.New("no known bundled TLS library")
	// ErrNotFound means there is a known library, but its functions could not
	// be identified beyond doubt. Hooking the wrong place could crash the
	// program, so it must be left alone.
	ErrNotFound = errors.New("TLS functions not identified")
)

// signature describes how to recognise a library's functions. Both libraries
// report errors with the name of the source file and a reason code, and those
// stay the same across builds while addresses do not.
type signature struct {
	library Library
	source  string
	read    func(reasons []int64) bool
	write   func(reasons []int64) bool
	// helper, if set, matches a function that the read function must call.
	helper func(reasons []int64) bool
}

func has(want ...int64) func([]int64) bool {
	return func(reasons []int64) bool {
		return !slices.ContainsFunc(want, func(w int64) bool { return !slices.Contains(reasons, w) })
	}
}

func only(want ...int64) func([]int64) bool {
	return func(reasons []int64) bool { return slices.Equal(reasons, want) }
}

var signatures = []signature{
	{
		library: BoringSSL,
		source:  "/ssl/ssl_lib.cc",
		// SSL_read rejects QUIC (66) and leaves the rest to ssl_read_impl,
		// which checks for a missing handshake (226) and renegotiation (215).
		// SSL_write does all of its own checks.
		read:   only(66),
		write:  has(66, 226),
		helper: only(215, 226),
	},
	{
		library: AWSLC,
		source:  "/crypto/fipsmodule/cipher/aead.c",
		read:    has(101, 103, 104),
		write:   has(103, 115, 117),
	},
}

type segment struct {
	addr   uint64
	offset uint64
	data   []byte
	exec   bool
}

// Locate finds the TLS libraries in the program at path.
func Locate(path string) ([]Target, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if info.Size() > maxProgramSize {
		return nil, fmt.Errorf("%w: program too large", ErrNotFound)
	}
	ef, err := elf.NewFile(f)
	if err != nil {
		return nil, ErrNoLibrary // a script, for example
	}
	if ef.Machine != elf.EM_X86_64 {
		return nil, fmt.Errorf("%w: %s programs are not supported", ErrNotFound, ef.Machine)
	}
	var targets []Target
	err = withMapping(f, info.Size(), func(data []byte) error {
		segments := loadable(ef, data)
		if err := checkLayout(segments, len(data)); err != nil {
			return err
		}
		targets, err = locate(segments)
		return err
	})
	return targets, err
}

// Limits for crafted files. Anyone can name a program like an agent.
const (
	maxProgramSize = 1 << 30
	maxSegments    = 64
	maxNames       = 8
	maxReferences  = 10000
)

// checkLayout rejects files that map the same bytes over and over.
func checkLayout(segments []segment, size int) error {
	total := 0
	for _, s := range segments {
		total += len(s.data)
	}
	if len(segments) > maxSegments || total > 2*size {
		return fmt.Errorf("%w: unusual program layout", ErrNotFound)
	}
	return nil
}

// withMapping calls use with the contents of f. If the file shrinks meanwhile,
// reading the missing part becomes an error instead of a crash.
func withMapping(f *os.File, size int64, use func([]byte) error) (err error) {
	// A private mapping would show the breakpoints of probes that others, such
	// as a second aicapture, have in the program.
	data, err := unix.Mmap(int(f.Fd()), 0, int(size), unix.PROT_READ, unix.MAP_SHARED)
	if err != nil {
		return fmt.Errorf("map %s: %w", f.Name(), err)
	}
	defer unix.Munmap(data)
	defer debug.SetPanicOnFault(debug.SetPanicOnFault(true))
	defer func() {
		if r := recover(); r != nil {
			fault, ok := r.(interface{ Addr() uintptr })
			if !ok {
				panic(r)
			}
			err = fmt.Errorf("%s changed while it was read (at %#x)", f.Name(), fault.Addr())
		}
	}()
	return use(data)
}

func loadable(ef *elf.File, data []byte) []segment {
	var segments []segment
	for _, p := range ef.Progs {
		if p.Type != elf.PT_LOAD || p.Off > uint64(len(data)) || p.Filesz > uint64(len(data))-p.Off {
			continue
		}
		segments = append(segments, segment{addr: p.Vaddr, offset: p.Off, data: data[p.Off : p.Off+p.Filesz], exec: p.Flags&elf.PF_X != 0})
	}
	return segments
}

func locate(segments []segment) ([]Target, error) {
	var targets []Target
	var failure error
	for _, sig := range signatures {
		sources := findStrings(segments, sig.source)
		if len(sources) > maxNames {
			failure = fmt.Errorf("%w: %s: its name appears too often", ErrNotFound, sig.library)
			continue
		}
		for _, source := range sources {
			functions := referringFunctions(segments, source)
			if len(functions) == 0 {
				continue // the name is there, but not the library
			}
			readers := functions
			if sig.helper != nil {
				helper, _ := pick(functions, sig.helper)
				readers = slices.DeleteFunc(slices.Clone(functions), func(f function) bool { return !slices.Contains(f.calls, helper) })
			}
			read, readErr := pick(readers, sig.read)
			write, writeErr := pick(functions, sig.write)
			if err := errors.Join(readErr, writeErr); err != nil {
				failure = fmt.Errorf("%w: %s: read %v, write %v", ErrNotFound, sig.library, readErr, writeErr)
				continue
			}
			targets = append(targets, Target{Library: sig.library, Read: read, Write: write})
		}
	}
	if len(targets) > 0 {
		return targets, nil
	}
	if failure != nil {
		return nil, failure
	}
	return nil, ErrNoLibrary
}

// pick returns the only function whose reasons match.
func pick(functions []function, match func([]int64) bool) (uint64, error) {
	var found []uint64
	for _, f := range functions {
		if match(f.reasons) {
			found = append(found, f.offset)
		}
	}
	if len(found) != 1 {
		return 0, fmt.Errorf("matched %d functions", len(found))
	}
	return found[0], nil
}

// findStrings returns the addresses of the constant strings that end in suffix.
func findStrings(segments []segment, suffix string) []uint64 {
	var out []uint64
	needle := append([]byte(suffix), 0)
	for _, s := range segments {
		if s.exec {
			continue
		}
		for from := 0; len(out) <= maxNames; {
			i := bytes.Index(s.data[from:], needle)
			if i < 0 {
				break
			}
			at := from + i
			start := bytes.LastIndexByte(s.data[:at], 0) + 1
			out = append(out, s.addr+uint64(start))
			from = at + len(needle)
		}
	}
	return out
}

type function struct {
	offset  uint64
	reasons []int64
	calls   []uint64
}

// referringFunctions returns the functions that mention the string at addr.
func referringFunctions(segments []segment, addr uint64) []function {
	var out []function
	seen := map[uint64]bool{}
	for _, s := range segments {
		if !s.exec {
			continue
		}
		for _, ref := range references(s, addr) {
			start, ok := functionStart(s.data, ref)
			if !ok || seen[s.offset+uint64(start)] {
				continue
			}
			seen[s.offset+uint64(start)] = true
			out = append(out, describe(s, start))
		}
	}
	return out
}

// references finds 4-byte operands that hold addr, either as such or relative
// to the end of the operand.
func references(s segment, addr uint64) []int {
	var out []int
	data := s.data
	for i := 3; i+4 <= len(data) && len(out) < maxReferences; i++ {
		v := binary.LittleEndian.Uint32(data[i:])
		if v == uint32(addr-(s.addr+uint64(i)+4)) && data[i-2] == 0x8d && data[i-1]&0xc7 == 0x05 || // lea addr(%rip), reg
			uint64(v) == addr && data[i-1]&0xf8 == 0xb8 { // mov $addr, reg
			out = append(out, i)
		}
	}
	return out
}

const (
	maxFunctionHead = 512
	maxFunction     = 4096
)

var prologue = []byte{0x55, 0x48, 0x89, 0xe5} // push %rbp; mov %rsp, %rbp

// functionStart finds the function around the operand at ref. Decoding from
// the start has to arrive exactly at the instruction with that operand, which
// rules out bytes that only look like a prologue.
func functionStart(code []byte, ref int) (int, bool) {
	for start := ref; start >= max(1, ref-maxFunctionHead*2); start-- {
		if !bytes.HasPrefix(code[start:], prologue) || !endsFunction(code[start-1]) {
			continue
		}
		for at := start; at < ref; {
			inst, err := x86asm.Decode(code[at:min(at+16, len(code))], 64)
			if err != nil {
				return 0, false
			}
			at += inst.Len
			if at == ref+4 {
				return start, true
			}
		}
		return 0, false
	}
	return 0, false
}

func endsFunction(b byte) bool { return b == 0xcc || b == 0xc3 || b == 0x90 }

// describe lists the functions that a function calls and the distinct reason
// codes that it reports. A reason is the third argument of an error call, set
// next to the line number in the fifth.
func describe(s segment, start int) function {
	code := s.data[start:]
	f := function{offset: s.offset + uint64(start)}
	reasonAt, lineAt := -10, -10
	var reason int64
	for at, n := 0, 0; at < min(len(code), maxFunction); n++ {
		if code[at] == 0xcc {
			break
		}
		inst, err := x86asm.Decode(code[at:min(at+16, len(code))], 64)
		if err != nil {
			break
		}
		if rel, ok := inst.Args[0].(x86asm.Rel); ok && inst.Op == x86asm.CALL {
			f.calls = append(f.calls, f.offset+uint64(int64(at+inst.Len)+int64(rel)))
		}
		if inst.Op == x86asm.MOV {
			if v, ok := inst.Args[1].(x86asm.Imm); ok {
				switch inst.Args[0] {
				case x86asm.EDX:
					reason, reasonAt = int64(v), n
				case x86asm.R8L:
					lineAt = n
				}
				if reasonAt >= 0 && lineAt >= 0 && max(reasonAt, lineAt)-min(reasonAt, lineAt) <= 4 {
					f.reasons = append(f.reasons, reason)
					reasonAt, lineAt = -10, -10
				}
			}
		}
		at += inst.Len
	}
	slices.Sort(f.reasons)
	f.reasons = slices.Compact(f.reasons)
	return f
}
