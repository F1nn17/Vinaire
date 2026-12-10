package authn

import "crypto/tls"

func nonNilTLS() *tls.ConnectionState { return &tls.ConnectionState{} }
