//go:build !linux || !amd64

package bundledtls

import "errors"

func openAttacher() (attacher, error) {
	return nil, errors.New("bundled TLS libraries can only be read on x86-64 Linux")
}
