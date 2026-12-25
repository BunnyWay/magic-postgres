package backup

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"testing"
)

func TestSecretNeverAppears(t *testing.T) {
	c := testConfig()
	c.Passphrase = testPassphrase
	var out bytes.Buffer
	for _, verb := range []string{"%v", "%+v", "%#v", "%s", "%q", "%x", "%X", "%d", "%t"} {
		fmt.Fprintf(&out, verb+" "+verb+" "+verb+"\n", c, &c, c.SecretKey)
	}
	encoded, err := json.Marshal(c)
	if err != nil {
		t.Fatal(err)
	}
	out.Write(encoded)
	slog.New(slog.NewTextHandler(&out, nil)).Info("", "config", c, "key", c.SecretKey)
	slog.New(slog.NewJSONHandler(&out, nil)).Info("", "config", c, "key", c.SecretKey)
	for _, secret := range []string{testKey, testPassphrase} {
		for form, text := range map[string]string{"plain": secret, "hex": fmt.Sprintf("%x", secret), "HEX": fmt.Sprintf("%X", secret)} {
			if strings.Contains(out.String(), text) {
				t.Errorf("a secret appears as %s", form)
			}
		}
	}
}
