package client

import (
	"testing"

	"squadvoice/internal/e2e"
)

// The identity E2EStats reports for a key is fixed when the key is made. It was
// once computed from the secret at every call, without a lock, so a reader that
// held the key while it was being replaced hashed a half wiped secret and
// reported a second fingerprint under the name of the first key.
func TestKeyInfoDoesNotChangeWhenTheKeyIsWiped(t *testing.T) {
	k, err := e2e.NewSenderKey(e2e.ClassRoom, 7, 0)
	if err != nil {
		t.Fatal(err)
	}
	ss := newSealState(k, nil)
	before := infoOf(ss)
	if before.Fingerprint == 0 || before.Epoch != 7 || before.KeyID != 0 {
		t.Fatalf("bad key info %+v", before)
	}
	ss.wipe()
	if after := infoOf(ss); after != before {
		t.Fatalf("the key info changed when the key was wiped: %+v, then %+v", before, after)
	}
}
