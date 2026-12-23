package signing

import (
	"errors"
	"testing"

	"github.com/swartznet/swartznet/contracts/sign"
)

// docs/11: wrong-length pubkey/sig is a plain error, neither sentinel.
func TestVerifyWrongLengthIsNeitherSentinel(t *testing.T) {
	t.Parallel()
	var ih [20]byte
	for name, c := range map[string]struct{ pub, sig []byte }{
		"short pub": {make([]byte, 31), make([]byte, 64)},
		"short sig": {make([]byte, 32), make([]byte, 63)},
	} {
		_, err := sign.Verify(c.pub, c.sig, ih)
		if err == nil || errors.Is(err, sign.ErrBadSignature) || errors.Is(err, sign.ErrNotSigned) {
			t.Errorf("%s: err = %v, want a plain error", name, err)
		}
	}
}
