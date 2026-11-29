package auth

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/subtle"
	_ "embed"
	"encoding/base64"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"sync"
	"unicode/utf8"

	"golang.org/x/crypto/argon2"
)

const (
	Argon2MemoryKiB uint32 = 64 * 1024 // 64 MiB
	Argon2Time      uint32 = 3
	Argon2Threads   uint8  = 2
	Argon2SaltLen          = 16
	Argon2KeyLen    uint32 = 32

	MinPasswordRunes = 12
	MaxPasswordRunes = 128

	MaxConcurrentHashes = 5
)

var (
	ErrPasswordTooShort = errors.New("password must be at least 12 characters")
	ErrPasswordTooLong  = errors.New("password must be at most 128 characters")
	ErrPasswordCommon   = errors.New("password is too common")
	ErrInvalidHash      = errors.New("invalid password hash format")
)

//go:embed common_passwords.txt
var commonPasswordsRaw []byte

var (
	commonPasswordsOnce sync.Once
	commonPasswordsSet  map[string]struct{}

	// Bounded semaphore to prevent memory exhaustion under concurrent logins/signups.
	hashSemaphore = make(chan struct{}, MaxConcurrentHashes)

	// Precomputed dummy argon2id hash with standard parameters (m=65536,t=3,p=2)
	// used to equalize verification timing when an email is unknown.
	dummyHashOnce sync.Once
	dummyHashPHC  string
)

func loadCommonPasswords() {
	commonPasswordsOnce.Do(func() {
		set := make(map[string]struct{}, 10500)
		scanner := bufio.NewScanner(bytes.NewReader(commonPasswordsRaw))
		for scanner.Scan() {
			line := strings.TrimSpace(scanner.Text())
			if line != "" {
				set[strings.ToLower(line)] = struct{}{}
			}
		}
		commonPasswordsSet = set
	})
}

func getDummyHash() string {
	dummyHashOnce.Do(func() {
		salt := make([]byte, Argon2SaltLen)
		// Deterministic dummy salt is fine because this hash is never matched as a real credential.
		copy(salt, []byte("metis-dummy-salt"))
		dk := argon2.IDKey([]byte("dummy-password-for-timing"), salt, Argon2Time, Argon2MemoryKiB, Argon2Threads, Argon2KeyLen)
		dummyHashPHC = formatArgon2idPHC(Argon2Time, Argon2MemoryKiB, Argon2Threads, salt, dk)
	})
	return dummyHashPHC
}

// IsCommonPassword checks whether the NFKC-normalized password appears in the bundled common-password list.
func IsCommonPassword(password string) bool {
	loadCommonPasswords()
	norm := NormalizeNFKC(password)
	_, ok := commonPasswordsSet[strings.ToLower(norm)]
	return ok
}

// ValidatePassword normalizes password with NFKC, enforces 12-128 character length,
// and rejects passwords on the bundled common-password list.
func ValidatePassword(password string) (string, error) {
	norm := NormalizeNFKC(password)
	n := utf8.RuneCountInString(norm)
	if n < MinPasswordRunes {
		return "", ErrPasswordTooShort
	}
	if n > MaxPasswordRunes {
		return "", ErrPasswordTooLong
	}
	if IsCommonPassword(norm) {
		return "", ErrPasswordCommon
	}
	return norm, nil
}

func acquireHashSlot(ctx context.Context) error {
	select {
	case hashSemaphore <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func releaseHashSlot() {
	<-hashSemaphore
}

// HashPassword validates and hashes a password using argon2id (m=64MiB, t=3, p=2, 16B salt, 32B output).
func HashPassword(ctx context.Context, password string) (string, error) {
	norm, err := ValidatePassword(password)
	if err != nil {
		return "", err
	}
	return hashNormalized(ctx, norm)
}

func hashNormalized(ctx context.Context, norm string) (string, error) {
	if err := acquireHashSlot(ctx); err != nil {
		return "", err
	}
	defer releaseHashSlot()

	salt := make([]byte, Argon2SaltLen)
	if _, err := rand.Read(salt); err != nil {
		return "", fmt.Errorf("generate salt: %w", err)
	}

	dk := argon2.IDKey([]byte(norm), salt, Argon2Time, Argon2MemoryKiB, Argon2Threads, Argon2KeyLen)
	return formatArgon2idPHC(Argon2Time, Argon2MemoryKiB, Argon2Threads, salt, dk), nil
}

func formatArgon2idPHC(t, m uint32, p uint8, salt, hash []byte) string {
	b64Salt := base64.RawStdEncoding.EncodeToString(salt)
	b64Hash := base64.RawStdEncoding.EncodeToString(hash)
	return fmt.Sprintf("$argon2id$v=%d$m=%d,t=%d,p=%d$%s$%s", argon2.Version, m, t, p, b64Salt, b64Hash)
}

type parsedArgon2id struct {
	version int
	memory  uint32
	time    uint32
	threads uint8
	salt    []byte
	hash    []byte
	hashLen uint32
}

func parseArgon2idPHC(encoded string) (parsedArgon2id, error) {
	parts := strings.Split(encoded, "$")
	if len(parts) != 6 || parts[0] != "" || parts[1] != "argon2id" {
		return parsedArgon2id{}, ErrInvalidHash
	}

	if !strings.HasPrefix(parts[2], "v=") {
		return parsedArgon2id{}, ErrInvalidHash
	}
	ver, err := strconv.Atoi(strings.TrimPrefix(parts[2], "v="))
	if err != nil {
		return parsedArgon2id{}, ErrInvalidHash
	}

	var mem, iter, par uint64
	for _, kv := range strings.Split(parts[3], ",") {
		switch {
		case strings.HasPrefix(kv, "m="):
			mem, err = strconv.ParseUint(strings.TrimPrefix(kv, "m="), 10, 32)
		case strings.HasPrefix(kv, "t="):
			iter, err = strconv.ParseUint(strings.TrimPrefix(kv, "t="), 10, 32)
		case strings.HasPrefix(kv, "p="):
			par, err = strconv.ParseUint(strings.TrimPrefix(kv, "p="), 10, 8)
		default:
			return parsedArgon2id{}, ErrInvalidHash
		}
		if err != nil {
			return parsedArgon2id{}, ErrInvalidHash
		}
	}
	if mem == 0 || iter == 0 || par == 0 {
		return parsedArgon2id{}, ErrInvalidHash
	}

	salt, err := base64.RawStdEncoding.DecodeString(parts[4])
	if err != nil || len(salt) == 0 {
		return parsedArgon2id{}, ErrInvalidHash
	}
	hash, err := base64.RawStdEncoding.DecodeString(parts[5])
	if err != nil || len(hash) == 0 {
		return parsedArgon2id{}, ErrInvalidHash
	}
	hashLen := len(hash)
	if hashLen < 0 || int64(hashLen) > math.MaxUint32 {
		return parsedArgon2id{}, ErrInvalidHash
	}

	return parsedArgon2id{
		version: ver,
		memory:  uint32(mem),
		time:    uint32(iter),
		threads: uint8(par),
		salt:    salt,
		hash:    hash,
		hashLen: uint32(hashLen),
	}, nil
}

// VerifyPassword verifies password (NFKC-normalized) against encodedHash and reports whether a rehash is needed.
func VerifyPassword(ctx context.Context, password, encodedHash string) (matched bool, needsRehash bool, err error) {
	parsed, err := parseArgon2idPHC(encodedHash)
	if err != nil {
		return false, false, err
	}

	if err := acquireHashSlot(ctx); err != nil {
		return false, false, err
	}
	defer releaseHashSlot()

	norm := NormalizeNFKC(password)
	computed := argon2.IDKey([]byte(norm), parsed.salt, parsed.time, parsed.memory, parsed.threads, parsed.hashLen)
	if subtle.ConstantTimeCompare(computed, parsed.hash) != 1 {
		return false, false, nil
	}
	return true, NeedsRehash(encodedHash), nil
}

// DummyVerify runs an argon2id verification against a precomputed dummy hash
// so unknown-email login attempts take the same time as real password checks.
func DummyVerify(ctx context.Context, password string) error {
	_, _, err := VerifyPassword(ctx, password, getDummyHash())
	return err
}

// VerifyPasswordOrDummy verifies password against encodedHash when non-empty,
// or executes DummyVerify when encodedHash is empty (unknown user) to equalize timing.
func VerifyPasswordOrDummy(ctx context.Context, password, encodedHash string) (matched bool, needsRehash bool, err error) {
	if encodedHash == "" {
		if err := DummyVerify(ctx, password); err != nil {
			return false, false, err
		}
		return false, false, nil
	}
	return VerifyPassword(ctx, password, encodedHash)
}

// NeedsRehash returns true if encodedHash uses weaker parameters than the current argon2id policy.
func NeedsRehash(encodedHash string) bool {
	parsed, err := parseArgon2idPHC(encodedHash)
	if err != nil {
		return true
	}
	return parsed.version != argon2.Version ||
		parsed.memory < Argon2MemoryKiB ||
		parsed.time < Argon2Time ||
		parsed.threads < Argon2Threads ||
		len(parsed.salt) < Argon2SaltLen ||
		parsed.hashLen < Argon2KeyLen
}
