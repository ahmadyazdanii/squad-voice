package resume

import "squadvoice/internal/identity"

func unprotectOther(b []byte) ([]byte, error) { return identity.Unprotect("something else", b) }
