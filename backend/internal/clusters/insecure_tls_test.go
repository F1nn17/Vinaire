package clusters

import "testing"

// A cluster stored without a CA certificate is verified against the system roots; skipping verification needs the
// operator's explicit CLUSTER_ALLOW_INSECURE_TLS=true. If the fallback to Insecure comes back, this fails.
func TestStoredClusterWithoutCAIsVerified(t *testing.T) {
	sc := StoredCluster{Name: "x", Server: "https://203.0.113.10:6443", Token: "t"}

	t.Setenv("CLUSTER_ALLOW_INSECURE_TLS", "")
	e, err := EntryFromStored(sc)
	if err != nil {
		t.Fatal(err)
	}
	if e.RESTConfig.TLSClientConfig.Insecure {
		t.Fatal("a cluster without a CA must not skip TLS verification by default")
	}

	t.Setenv("CLUSTER_ALLOW_INSECURE_TLS", "true")
	e, err = EntryFromStored(sc)
	if err != nil {
		t.Fatal(err)
	}
	if !e.RESTConfig.TLSClientConfig.Insecure {
		t.Fatal("the operator's opt-out should still work")
	}

	t.Setenv("CLUSTER_ALLOW_INSECURE_TLS", "yes") // only the exact documented value counts
	if e, _ = EntryFromStored(sc); e.RESTConfig.TLSClientConfig.Insecure {
		t.Fatal(`only "true" opts out`)
	}
}
