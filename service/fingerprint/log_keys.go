/*
Copyright (C) 2023-2026 QuantumNous

This program is free software: you can redistribute it and/or modify
it under the terms of the GNU Affero General Public License as
published by the Free Software Foundation, either version 3 of the
License, or (at your option) any later version.

This program is distributed in the hope that it will be useful,
but WITHOUT ANY WARRANTY; without even the implied warranty of
MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE. See the
GNU Affero General Public License for more details.

You should have received a copy of the GNU Affero General Public License
along with this program. If not, see <https://www.gnu.org/licenses/>.

For commercial licensing, please contact support@quantumnous.com
*/

package fingerprint

import (
	"context"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"

	"golang.org/x/mod/sumdb/note"
	"gorm.io/gorm"
)

// The log signing key and the anchor signing key come only from the
// environment or from files, never from the database or an API. A value
// starting with "fpenc:v1:" is sealed with the data key. Keys are loaded
// per use and not cached, so a rotated key file takes effect at the next
// use without a restart.
const (
	EnvLogSigningKey             = "FINGERPRINT_LOG_SIGNING_KEY"
	EnvLogSigningKeyFile         = "FINGERPRINT_LOG_SIGNING_KEY_FILE"
	EnvLogPreviousSigningKey     = "FINGERPRINT_LOG_PREVIOUS_SIGNING_KEY"
	EnvLogPreviousSigningKeyFile = "FINGERPRINT_LOG_PREVIOUS_SIGNING_KEY_FILE"
	EnvAnchorKey                 = "FINGERPRINT_ANCHOR_KEY"
	EnvAnchorKeyFile             = "FINGERPRINT_ANCHOR_KEY_FILE"
)

// keyFileMaxBytes bounds a key file.
const keyFileMaxBytes = 16 << 10

// Key errors are fixed sentences: they never carry key text, file content
// or sealed blobs.
var (
	ErrLogSignerMissing   = common.NewMessage("The transparency log signing key is not configured")
	ErrLogSignerMalformed = common.NewMessage("The transparency log signing key is malformed")
	ErrLogOriginInvalid   = common.NewMessage("The transparency log signing key must be named after an origin such as example.com/fingerprint-log")
	ErrAnchorKeyMissing   = common.NewMessage("The anchor signing key is not configured")
	ErrAnchorKeyMalformed = common.NewMessage("The anchor signing key must be an ECDSA P-256 private key in PKCS#8 PEM")
)

// logOriginPattern is a log origin: a lower-case host name with at least
// one dot, an optional port, and the path /fingerprint-log.
var logOriginPattern = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]*[a-z0-9])?(\.[a-z0-9]([a-z0-9-]*[a-z0-9])?)+(:[0-9]{1,5})?/fingerprint-log$`)

// ValidateLogOrigin checks that origin can name the log.
func ValidateLogOrigin(origin string) error {
	if !logOriginPattern.MatchString(origin) {
		return ErrLogOriginInvalid
	}
	return nil
}

// LogSigner is a log signing key: its signer, its verifier key (derived
// from the signer key) and its name, the log origin.
type LogSigner struct {
	Signer note.Signer
	VKey   string
	Origin string
}

// LoadLogSigner loads the current log signing key, or with previous the
// previous one kept during a rotation. It returns (nil, nil) when the key is
// not configured.
func LoadLogSigner(previous bool) (*LogSigner, error) {
	valueEnv, fileEnv := EnvLogSigningKey, EnvLogSigningKeyFile
	if previous {
		valueEnv, fileEnv = EnvLogPreviousSigningKey, EnvLogPreviousSigningKeyFile
	}
	skey, err := readKeySetting(valueEnv, fileEnv)
	if err != nil || skey == "" {
		return nil, err
	}
	signer, err := note.NewSigner(skey)
	if err != nil {
		return nil, ErrLogSignerMalformed
	}
	// PRIVATE+KEY+<name>+<hash>+<base64(0x01 || seed)>; a name has no "+",
	// but the standard base64 of the seed may.
	parts := strings.SplitN(skey, "+", 5)
	if len(parts) != 5 {
		return nil, ErrLogSignerMalformed
	}
	keyData, err := base64.StdEncoding.DecodeString(parts[4])
	if err != nil || len(keyData) != 1+ed25519.SeedSize || keyData[0] != 1 {
		return nil, ErrLogSignerMalformed
	}
	public := ed25519.NewKeyFromSeed(keyData[1:]).Public().(ed25519.PublicKey)
	vkey, err := note.NewEd25519VerifierKey(signer.Name(), public)
	if err != nil {
		return nil, ErrLogSignerMalformed
	}
	if err := ValidateLogOrigin(signer.Name()); err != nil {
		return nil, err
	}
	return &LogSigner{Signer: signer, VKey: vkey, Origin: signer.Name()}, nil
}

// AnchorSigner is the ECDSA P-256 key that signs Rekor anchors, with its
// PKIX public key and its id, hex SHA-256 of that DER.
type AnchorSigner struct {
	Key       *ecdsa.PrivateKey
	PublicDER []byte
	KeyID     string
}

// LoadAnchorSigner loads the anchor signing key, or returns (nil, nil) when
// it is not configured.
func LoadAnchorSigner() (*AnchorSigner, error) {
	text, err := readKeySetting(EnvAnchorKey, EnvAnchorKeyFile)
	if err != nil || text == "" {
		return nil, err
	}
	block, _ := pem.Decode([]byte(text))
	if block == nil || block.Type != "PRIVATE KEY" {
		return nil, ErrAnchorKeyMalformed
	}
	parsed, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		return nil, ErrAnchorKeyMalformed
	}
	key, ok := parsed.(*ecdsa.PrivateKey)
	if !ok || key.Curve != elliptic.P256() {
		return nil, ErrAnchorKeyMalformed
	}
	der, err := x509.MarshalPKIXPublicKey(&key.PublicKey)
	if err != nil {
		return nil, ErrAnchorKeyMalformed
	}
	sum := sha256.Sum256(der)
	return &AnchorSigner{Key: key, PublicDER: der, KeyID: hex.EncodeToString(sum[:])}, nil
}

// publicKey is the anchor key as a keys entry lists it.
func (s *AnchorSigner) publicKey() AnchorKey {
	return AnchorKey{Algorithm: AnchorKeyAlgorithm, PublicKeyDER: base64.StdEncoding.EncodeToString(s.PublicDER), KeyID: s.KeyID}
}

// readKeySetting reads a key from the variable valueEnv or from the file
// fileEnv names, setting at most one of them, and opens it when it is
// sealed. It returns "" when neither is set. A key file that cannot be read
// is refused with a fixed sentence naming fileEnv; its path and the cause
// go to the server log only.
func readKeySetting(valueEnv, fileEnv string) (string, error) {
	value, path := os.Getenv(valueEnv), os.Getenv(fileEnv)
	if value != "" && path != "" {
		return "", common.NewMessage("Set either {{name}} or {{name}}_FILE, not both", map[string]any{"name": valueEnv})
	}
	if path != "" {
		data, err := readKeyFile(path)
		if err != nil {
			common.SysError(common.LogText("fingerprint key file %s cannot be read: %s", path, err.Error()))
			return "", common.NewMessage("The key file named by {{name}} cannot be read", map[string]any{"name": fileEnv})
		}
		value = string(data)
	}
	value = strings.TrimSpace(value)
	if !strings.HasPrefix(value, sealedPrefix) {
		return value, nil
	}
	plain, err := Open(value)
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(plain)), nil
}

// readKeyFile reads a key file of at most keyFileMaxBytes. A file readable
// by group or others is reported in the server log and still used:
// container secret mounts vary.
func readKeyFile(path string) ([]byte, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return nil, err
	}
	if info.Mode().Perm()&0o077 != 0 {
		common.SysError(common.LogText("fingerprint key file %s is readable by other users", path))
	}
	data, err := io.ReadAll(io.LimitReader(file, keyFileMaxBytes+1))
	if err != nil {
		return nil, err
	}
	if len(data) > keyFileMaxBytes {
		return nil, fmt.Errorf("larger than %d bytes", keyFileMaxBytes)
	}
	return data, nil
}

// Files keygen writes, with their modes.
const (
	keygenLogSigningFile  = "log-signing.key"
	keygenLogVerifierFile = "log-verifier.vkey"
	keygenAnchorFile      = "anchor-signing.pem"
	keygenAnchorPublic    = "anchor-public.pem"
)

const keygenUsage = "usage: new-api fingerprint keygen --origin <host>/fingerprint-log --out <dir> [--seal]"

// RunKeysCLI runs "new-api fingerprint <args>". The only command is keygen:
// it writes a new log signing key and anchor signing key into the --out
// directory (private files 0600, public files 0644, never over an existing
// file), sealed with the data key with --seal, and prints the public
// verifier key, the anchor key id and the variables to set; private
// material never reaches stdout or stderr. It returns the exit code: 0 ok,
// 1 error, 2 usage.
func RunKeysCLI(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 || args[0] != "keygen" {
		fmt.Fprintln(stderr, keygenUsage)
		return 2
	}
	flags := flag.NewFlagSet("keygen", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	origin := flags.String("origin", "", "")
	out := flags.String("out", "", "")
	seal := flags.Bool("seal", false, "")
	if err := flags.Parse(args[1:]); err != nil || flags.NArg() != 0 || *origin == "" || *out == "" {
		fmt.Fprintln(stderr, keygenUsage)
		return 2
	}
	if err := ValidateLogOrigin(*origin); err != nil {
		fmt.Fprintln(stderr, err.Error())
		return 1
	}
	dir, err := filepath.Abs(*out)
	if err != nil {
		fmt.Fprintln(stderr, err.Error())
		return 1
	}
	files := []struct {
		name string
		mode os.FileMode
		data string
	}{
		{name: keygenLogSigningFile, mode: 0o600},
		{name: keygenLogVerifierFile, mode: 0o644},
		{name: keygenAnchorFile, mode: 0o600},
		{name: keygenAnchorPublic, mode: 0o644},
	}
	for _, f := range files {
		if _, err := os.Lstat(filepath.Join(dir, f.name)); !errors.Is(err, os.ErrNotExist) {
			fmt.Fprintf(stderr, "fingerprint keygen: %s already exists in %s; nothing was written\n", f.name, dir)
			return 1
		}
	}
	skey, vkey, err := note.GenerateKey(rand.Reader, *origin)
	if err != nil {
		fmt.Fprintln(stderr, "fingerprint keygen: the log signing key could not be generated")
		return 1
	}
	anchor, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		fmt.Fprintln(stderr, "fingerprint keygen: the anchor signing key could not be generated")
		return 1
	}
	pkcs8, err := x509.MarshalPKCS8PrivateKey(anchor)
	if err != nil {
		fmt.Fprintln(stderr, "fingerprint keygen: the anchor signing key could not be encoded")
		return 1
	}
	publicDER, err := x509.MarshalPKIXPublicKey(&anchor.PublicKey)
	if err != nil {
		fmt.Fprintln(stderr, "fingerprint keygen: the anchor public key could not be encoded")
		return 1
	}
	files[0].data = skey + "\n"
	files[1].data = vkey + "\n"
	files[2].data = string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: pkcs8}))
	files[3].data = string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: publicDER}))
	if *seal {
		// The server reads CRYPTO_SECRET when it starts; this command does not
		// start it.
		if secret := os.Getenv("CRYPTO_SECRET"); secret != "" && !common.CryptoSecretFromEnv {
			common.CryptoSecretFromEnv, common.CryptoSecret = true, secret
		}
		for _, i := range []int{0, 2} {
			sealed, err := Seal([]byte(files[i].data))
			if err != nil {
				fmt.Fprintln(stderr, err.Error())
				return 1
			}
			files[i].data = sealed + "\n"
		}
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		fmt.Fprintln(stderr, err.Error())
		return 1
	}
	for _, f := range files {
		path := filepath.Join(dir, f.name)
		file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, f.mode)
		if err != nil {
			fmt.Fprintf(stderr, "fingerprint keygen: cannot create %s: %v\n", path, err)
			return 1
		}
		_, writeErr := file.WriteString(f.data)
		// The umask may have narrowed the mode; public files must be readable.
		chmodErr := file.Chmod(f.mode)
		closeErr := file.Close()
		if err := errors.Join(writeErr, chmodErr, closeErr); err != nil {
			fmt.Fprintf(stderr, "fingerprint keygen: cannot write %s: %v\n", path, err)
			return 1
		}
	}
	keyID := sha256.Sum256(publicDER)
	fmt.Fprintf(stdout, "log verifier key: %s\nanchor key id: %s\n\n%s=%s\n%s=%s\n",
		vkey, hex.EncodeToString(keyID[:]),
		EnvLogSigningKeyFile, filepath.Join(dir, keygenLogSigningFile),
		EnvAnchorKeyFile, filepath.Join(dir, keygenAnchorFile))
	return 0
}

// LogKeyChange is the result of ChangeLogKeys.
type LogKeyChange struct {
	LogIndex        int64    `json:"log_index"`
	Change          string   `json:"change"`
	LogVerifierKeys []string `json:"log_verifier_keys"`
	AnchorKeyIDs    []string `json:"anchor_key_ids"`
}

var (
	errLogKeyInUse              = common.NewMessage("This log signing key is already in use")
	errAnchorKeyInUse           = common.NewMessage("This anchor signing key is already in use")
	errPreviousLogKeyMissing    = common.NewMessage("The previous log signing key must be configured to rotate the log key")
	errLogKeyRotationUnverified = common.NewMessage("No checkpoint signed by the previous key covers the key rotation yet")
)

// ChangeLogKeys appends a keys entry for action:
//   - add_log_key lists the configured signing key after the listed keys,
//     which needs the previous key configured, so the next checkpoint is
//     signed by both; with reason compromise it lists the new key alone;
//   - retire_log_key lists only the configured key, once a stored
//     checkpoint covering the rotation carries a valid signature by a
//     previous key;
//   - set_anchor_key lists only the configured anchor key.
//
// reason is "", scheduled or compromise.
func ChangeLogKeys(ctx context.Context, action, reason string) (LogKeyChange, error) {
	if !slices.Contains([]string{LogKeysAddLogKey, LogKeysRetireLogKey, LogKeysSetAnchorKey}, action) {
		return LogKeyChange{}, common.NewMessage("Log key action {{action}} is not supported", map[string]any{"action": action})
	}
	if !slices.Contains([]string{"", LogKeyReasonScheduled, LogKeyReasonCompromise}, reason) {
		return LogKeyChange{}, common.NewMessage("Invalid parameters")
	}
	signer, err := LoadLogSigner(false)
	if err != nil {
		return LogKeyChange{}, err
	}
	if signer == nil {
		return LogKeyChange{}, ErrLogSignerMissing
	}
	var previous *LogSigner
	var anchor *AnchorSigner
	switch action {
	case LogKeysAddLogKey:
		if reason != LogKeyReasonCompromise {
			if previous, err = LoadLogSigner(true); err != nil {
				return LogKeyChange{}, err
			}
			if previous == nil {
				return LogKeyChange{}, errPreviousLogKeyMissing
			}
		}
	case LogKeysSetAnchorKey:
		if anchor, err = LoadAnchorSigner(); err != nil {
			return LogKeyChange{}, err
		}
		if anchor == nil {
			return LogKeyChange{}, ErrAnchorKeyMissing
		}
	}
	var body LogKeysBody
	entry, _, err := AppendForSubject(ctx,
		func(tx *gorm.DB) (bool, int64, error) {
			_, err := model.LockFpLogState(tx)
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return false, 0, ErrLogNotInitialized
			}
			return false, 0, err
		},
		func(tx *gorm.DB) (LogAppend, error) {
			state, err := model.GetFpLogState(tx)
			if err != nil {
				return LogAppend{}, err
			}
			if signer.Origin != state.Origin {
				return LogAppend{}, errLogOriginMismatch(signer.Origin, state.Origin)
			}
			latest, current, err := latestLogKeys(tx, 0)
			if err != nil {
				return LogAppend{}, err
			}
			body = LogKeysBody{
				Origin: state.Origin, LogVerifierKeys: slices.Clone(current.LogVerifierKeys), AnchorKeys: slices.Clone(current.AnchorKeys),
				Change: action, Reason: reason, Rekor: current.Rekor, OTSCalendars: current.OTSCalendars,
			}
			switch action {
			case LogKeysAddLogKey:
				if slices.Contains(current.LogVerifierKeys, signer.VKey) {
					return LogAppend{}, errLogKeyInUse
				}
				if previous != nil && !slices.Contains(current.LogVerifierKeys, previous.VKey) {
					return LogAppend{}, errPreviousLogKeyMissing
				}
				body.LogVerifierKeys = append(body.LogVerifierKeys, signer.VKey)
				if reason == LogKeyReasonCompromise {
					body.LogVerifierKeys = []string{signer.VKey}
				}
			case LogKeysRetireLogKey:
				if !slices.Contains(current.LogVerifierKeys, signer.VKey) || len(current.LogVerifierKeys) < 2 {
					return LogAppend{}, errLogKeyRotationUnverified
				}
				if err := checkRotationCheckpoint(tx, latest.LogIndex, current.LogVerifierKeys, signer.VKey); err != nil {
					return LogAppend{}, err
				}
				body.LogVerifierKeys = []string{signer.VKey}
			case LogKeysSetAnchorKey:
				if len(current.AnchorKeys) == 1 && current.AnchorKeys[0].KeyID == anchor.KeyID {
					return LogAppend{}, errAnchorKeyInUse
				}
				body.AnchorKeys = []AnchorKey{anchor.publicKey()}
			}
			return LogAppend{Type: LogEntryKeys, Body: body, Subject: "keys:" + action}, nil
		}, nil)
	if err != nil {
		return LogKeyChange{}, err
	}
	change := LogKeyChange{LogIndex: entry.Index, Change: action, LogVerifierKeys: body.LogVerifierKeys, AnchorKeyIDs: []string{}}
	for _, key := range body.AnchorKeys {
		change.AnchorKeyIDs = append(change.AnchorKeyIDs, key.KeyID)
	}
	return change, nil
}

// checkRotationCheckpoint succeeds when a stored checkpoint of a tree that
// contains the keys entry at index carries a valid signature by one of keys
// other than the new key.
func checkRotationCheckpoint(tx *gorm.DB, index int64, keys []string, newKey string) error {
	var verifiers []note.Verifier
	for _, key := range keys {
		if key == newKey {
			continue
		}
		verifier, err := note.NewVerifier(key)
		if err != nil {
			return err
		}
		verifiers = append(verifiers, verifier)
	}
	checkpoints, err := model.ListFpCheckpointsTx(tx, index, 0)
	if err != nil {
		return err
	}
	for _, c := range checkpoints {
		if n, err := note.Open([]byte(c.SignedNote), note.VerifierList(verifiers...)); err == nil && len(n.Sigs) > 0 {
			return nil
		}
	}
	return errLogKeyRotationUnverified
}

// latestLogKeys returns the newest keys entry before index before (before
// <= 0 for the whole log) and its body.
func latestLogKeys(db *gorm.DB, before int64) (*model.FpLogEntry, LogKeysBody, error) {
	entry, err := model.GetLatestFpLogEntry(db, model.FpLogEntryFilter{Type: string(LogEntryKeys), To: before}, 0)
	if err != nil {
		return nil, LogKeysBody{}, err
	}
	if entry == nil {
		return nil, LogKeysBody{}, errors.New("fingerprint: the log has no keys entry")
	}
	var envelope struct {
		Body LogKeysBody `json:"body"`
	}
	if err := common.UnmarshalJsonStr(string(entry.CanonicalJSON), &envelope); err != nil {
		return nil, LogKeysBody{}, fmt.Errorf("fingerprint: decode log entry %d: %w", entry.LogIndex, err)
	}
	return entry, envelope.Body, nil
}

func errLogOriginMismatch(name, origin string) *common.Message {
	return common.NewMessage("The transparency log signing key belongs to {{name}}, but the log origin is {{origin}}",
		map[string]any{"name": name, "origin": origin})
}
