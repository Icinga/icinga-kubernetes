package daemon

import (
	"encoding/pem"
	"testing"

	"github.com/icinga/icinga-kubernetes/internal/schema"
)

func TestPemFromDb(t *testing.T) {
	block := string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: []byte("cert")}))

	tests := map[string]struct {
		value   string
		wantErr bool
	}{
		"Pem":       {block, false},
		"PemChain":  {block + block, false},
		"Path":      {"/var/run/secrets/kubernetes.io/serviceaccount/token", true},
		"Empty":     {"", true},
		"NoEnd":     {"-----BEGIN CERTIFICATE-----\nY2VydA==\n", true},
		"NoPemData": {"-----BEGIN CERTIFICATE-----", true},
		// icinga-go-library also takes such a value as PEM content, not as a path,
		// because pem.Decode skips text before the first block.
		"TextBeforePem": {"/etc/passwd\n" + block, false},
	}

	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			got, err := pemFromDb(schema.ConfigKeyPrometheusCa, tt.value)
			if (err != nil) != tt.wantErr {
				t.Fatalf("pemFromDb() error = %v, wantErr %v", err, tt.wantErr)
			}

			if !tt.wantErr && got != tt.value {
				t.Errorf("pemFromDb() = %q, want %q", got, tt.value)
			}
		})
	}
}
