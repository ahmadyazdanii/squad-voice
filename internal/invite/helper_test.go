package invite

import "squadvoice/internal/proto"

func protoEncode(b []byte) string { return proto.EncodeBase32(b) }
