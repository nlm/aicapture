package config

import (
	"fmt"
	"strconv"
	"strings"
)

const (
	defaultMaxRequestBody Size = 1 << 20
	// maxSize is what the live store and the decompression hold at most.
	maxSize Size = 64 << 20
)

// Size is a number of bytes, written like 4MiB, 512KiB or 1000.
type Size int64

func (s *Size) UnmarshalText(text []byte) error {
	number := strings.ToLower(strings.TrimSpace(string(text)))
	number = strings.TrimSuffix(strings.TrimSuffix(number, "b"), "i")
	unit := Size(1)
	if n, ok := strings.CutSuffix(number, "k"); ok {
		number, unit = n, 1<<10
	} else if n, ok := strings.CutSuffix(number, "m"); ok {
		number, unit = n, 1<<20
	}
	n, err := strconv.ParseInt(strings.TrimSpace(number), 10, 64)
	if err != nil || n < 1 || Size(n) > maxSize/unit {
		return fmt.Errorf("invalid size %q: must be a whole number of bytes, KiB or MiB, from 1 to %s", text, maxSize)
	}
	*s = Size(n) * unit
	return nil
}

func (s Size) String() string {
	switch {
	case s >= 1<<20 && s%(1<<20) == 0:
		return strconv.FormatInt(int64(s>>20), 10) + "MiB"
	case s >= 1<<10 && s%(1<<10) == 0:
		return strconv.FormatInt(int64(s>>10), 10) + "KiB"
	}
	return strconv.FormatInt(int64(s), 10)
}
