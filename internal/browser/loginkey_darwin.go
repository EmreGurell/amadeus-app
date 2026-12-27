package browser

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"os/exec"
	"strings"
	"sync"
	"time"

	"amadeus/internal/envfilter"
)

const keychainService = "Amadeus browser logins"

// LoginKey keeps the key of the remembered logins in the person's login
// keychain, through the system's own program: the new key goes in on its
// standard input, never on a command line. Asked once a process.
func LoginKey(string) func(bool) ([]byte, error) {
	var mu sync.Mutex
	var kept []byte
	return func(create bool) ([]byte, error) {
		mu.Lock()
		defer mu.Unlock()
		if kept != nil {
			return kept, nil
		}
		out, err := security("", "find-generic-password", "-s", keychainService, "-a", "amadeus", "-w")
		var exit *exec.ExitError
		if errors.As(err, &exit) && exit.ExitCode() == 44 && create { // no such item
			key := make([]byte, 32)
			if _, err := rand.Read(key); err != nil {
				return nil, err
			}
			if _, err := security("add-generic-password -s \""+keychainService+"\" -a amadeus -T /usr/bin/security -w "+hex.EncodeToString(key)+"\n", "-i"); err != nil {
				return nil, err
			}
			// -i does not say how its commands went: read it back.
			out, err = security("", "find-generic-password", "-s", keychainService, "-a", "amadeus", "-w")
			if err != nil {
				return nil, err
			}
		} else if err != nil {
			return nil, err
		}
		key, err := hex.DecodeString(strings.TrimSpace(out))
		if err != nil || len(key) != 32 {
			return nil, errors.New("browser: bad login key")
		}
		kept = key
		return key, nil
	}
}

func security(in string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	cmd := envfilter.CommandContext(ctx, "/usr/bin/security", args...)
	cmd.Stdin = strings.NewReader(in)
	var out bytes.Buffer
	cmd.Stdout = &out
	err := cmd.Run()
	return out.String(), err
}
