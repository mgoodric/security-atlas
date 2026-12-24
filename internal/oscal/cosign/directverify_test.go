package cosign

import (
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/pem"
	"errors"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"
)

type runnerFunc func(context.Context, string, []string, []byte, ...string) ([]byte, []byte, error)

func (f runnerFunc) run(ctx context.Context, bin string, env []string, stdin []byte, args ...string) ([]byte, []byte, error) {
	return f(ctx, bin, env, stdin, args...)
}

func publicPEM(t *testing.T, pub crypto.PublicKey) []byte {
	t.Helper()
	der, err := x509.MarshalPKIXPublicKey(pub)
	if err != nil {
		t.Fatalf("public key: %v", err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der})
}

func signWith(t *testing.T, key crypto.Signer, hash crypto.Hash, message []byte) []byte {
	t.Helper()
	if hash != 0 {
		h := hash.New()
		h.Write(message)
		message = h.Sum(nil)
	}
	sig, err := key.Sign(rand.Reader, message, hash)
	if err != nil {
		t.Fatalf("sign: %v", err)
	}
	return []byte(base64.StdEncoding.EncodeToString(sig))
}

func ecKey(t *testing.T, curve elliptic.Curve) *ecdsa.PrivateKey {
	t.Helper()
	k, err := ecdsa.GenerateKey(curve, rand.Reader)
	if err != nil {
		t.Fatalf("ecdsa key: %v", err)
	}
	return k
}

func rsaKey(t *testing.T, bits int) *rsa.PrivateKey {
	t.Helper()
	k, err := rsa.GenerateKey(rand.Reader, bits)
	if err != nil {
		t.Fatalf("rsa key: %v", err)
	}
	return k
}

// The direct check takes only the hashes cosign does not try for the key.
func TestDirectCheck(t *testing.T) {
	t.Parallel()
	message := []byte("digest-bytes")
	hashes := map[string]crypto.Hash{"sha256": crypto.SHA256, "sha384": crypto.SHA384, "sha512": crypto.SHA512}
	for name, tc := range map[string]struct {
		key, other crypto.Signer
		cosignHash string
	}{
		"P-256": {ecKey(t, elliptic.P256()), ecKey(t, elliptic.P256()), "sha256"},
		"P-384": {ecKey(t, elliptic.P384()), ecKey(t, elliptic.P384()), "sha384"},
		"P-521": {ecKey(t, elliptic.P521()), ecKey(t, elliptic.P521()), "sha512"},
		"RSA":   {rsaKey(t, 2048), rsaKey(t, 2048), "sha256"},
	} {
		pub, otherPub := publicPEM(t, tc.key.Public()), publicPEM(t, tc.other.Public())
		for hashName, h := range hashes {
			sig := signWith(t, tc.key, h, message)
			want := hashName != tc.cosignHash
			if got, ok := directCheck(pub, message, sig, false); ok != want || (ok && got != hashName) {
				t.Errorf("%s %s: directCheck = %q, %v; want %v", name, hashName, got, ok, want)
			}
			changed := slices.Clone(sig)
			changed[10] = 'A' + (changed[10]-'A'+1)%26
			for what, c := range map[string]struct{ pub, message, sig []byte }{
				"changed content":   {pub, []byte("other bytes"), sig},
				"changed signature": {pub, message, changed},
				"wrong key":         {otherPub, message, sig},
			} {
				if _, ok := directCheck(c.pub, c.message, c.sig, false); ok {
					t.Errorf("%s %s: %s verified", name, hashName, what)
				}
			}
		}
		for hashName, h := range map[string]crypto.Hash{"sha1": crypto.SHA1, "sha224": crypto.SHA224} {
			if _, ok := directCheck(pub, message, signWith(t, tc.key, h, message), false); ok {
				t.Errorf("%s: a %s signature verified", name, hashName)
			}
		}
	}
}

// A cosign before v3.1.7 knows neither --rekor-threshold nor the key's own
// hash, so the direct check takes SHA-384 and -512 from it and not SHA-256.
func TestVerifyBlob_LegacyCosign(t *testing.T) {
	t.Parallel()
	blob := []byte("digest-bytes")
	key := ecKey(t, elliptic.P384())
	pub := publicPEM(t, key.Public())
	for name, tc := range map[string]struct {
		hash   crypto.Hash
		direct string
		want   error
	}{
		"the key's own": {crypto.SHA384, "sha384", nil},
		"SHA-512":       {crypto.SHA512, "sha512", nil},
		"SHA-256":       {crypto.SHA256, "", ErrVerifyFailed},
	} {
		rc := &refusingCosign{pub: pub}
		var tlog []string
		legacy := runnerFunc(func(ctx context.Context, bin string, env []string, stdin []byte, args ...string) ([]byte, []byte, error) {
			if slices.Contains(args, "--rekor-threshold=0") {
				tlog = append(tlog, "new")
				return nil, []byte("Error: unknown flag: --rekor-threshold"), errors.New("exit status 1")
			}
			if slices.Contains(args, "--insecure-ignore-tlog=true") {
				tlog = append(tlog, "old")
			}
			return rc.run(ctx, bin, env, stdin, args...)
		})
		var direct string
		c := New(withRunner(legacy), WithDirectCheckNotice(func(h string) { direct = h }))
		err := c.VerifyBlob(context.Background(), "awskms:///alias/k", blob, signWith(t, key, tc.hash, blob))
		if !errors.Is(err, tc.want) || direct != tc.direct {
			t.Errorf("%s: err = %v, direct = %q; want %v, %q", name, err, direct, tc.want, tc.direct)
		}
		if want := []string{"new", "old", "new", "old"}; !slices.Equal(tlog, want) {
			t.Errorf("%s: tlog flags = %v, want %v", name, tlog, want)
		}
	}
}

// Nothing but ECDSA on the three curves and RSA from 2048 bits, PKCS #1 v1.5.
func TestDirectCheck_RefusesOtherKeys(t *testing.T) {
	t.Parallel()
	message := []byte("digest-bytes")
	small := rsaKey(t, 1024)
	p224 := ecKey(t, elliptic.P224())
	edPub, edKey, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("ed25519 key: %v", err)
	}
	pss := rsaKey(t, 2048)
	digest := crypto.SHA384.New()
	digest.Write(message)
	pssSig, err := rsa.SignPSS(rand.Reader, pss, crypto.SHA384, digest.Sum(nil), nil)
	if err != nil {
		t.Fatalf("PSS sign: %v", err)
	}
	for name, tc := range map[string]struct{ pub, sig []byte }{
		"RSA-1024":   {publicPEM(t, small.Public()), signWith(t, small, crypto.SHA384, message)},
		"P-224":      {publicPEM(t, p224.Public()), signWith(t, p224, crypto.SHA384, message)},
		"ed25519":    {publicPEM(t, edPub), signWith(t, edKey, 0, message)},
		"RSA-PSS":    {publicPEM(t, pss.Public()), []byte(base64.StdEncoding.EncodeToString(pssSig))},
		"not a PEM":  {[]byte("nope"), []byte("c2ln")},
		"not a key":  {pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: []byte("x")}), []byte("c2ln")},
		"not base64": {publicPEM(t, pss.Public()), []byte("!!")},
	} {
		if hash, ok := directCheck(tc.pub, message, tc.sig, false); ok {
			t.Errorf("%s: verified with %s", name, hash)
		}
	}
}

// refusingCosign refuses every verification and exports pub.
type refusingCosign struct {
	pub  []byte
	fail map[string]error // by argv[0], or "verify exported"
	runs []string
}

func (r *refusingCosign) run(_ context.Context, _ string, _ []string, _ []byte, args ...string) ([]byte, []byte, error) {
	step := args[0]
	if step == "verify-blob" && strings.HasSuffix(flagValue(args, "--key"), "key.pub") {
		step = "verify exported"
	}
	r.runs = append(r.runs, step)
	if err := r.fail[step]; err != nil {
		return nil, []byte("refused at " + step), err
	}
	if step == "public-key" {
		return r.pub, nil, nil
	}
	if strings.HasPrefix(step, "verify") {
		return nil, []byte("refused at " + step), errors.New("exit status 1")
	}
	return nil, nil, nil
}

func TestVerifyBlob_AfterARefusal(t *testing.T) {
	t.Parallel()
	const ref = "awskms:///alias/k"
	blob := []byte("digest-bytes")
	key := ecKey(t, elliptic.P384())
	pub := publicPEM(t, key.Public())
	other := signWith(t, key, crypto.SHA256, blob)
	all := []string{"bundle", "verify-blob", "public-key", "verify exported"}
	exit := errors.New("exit status 1")
	for name, tc := range map[string]struct {
		sig    []byte
		fail   map[string]error
		runs   []string
		direct string
		want   error
	}{
		"other hash":            {sig: other, runs: all, direct: "sha256"},
		"cosign's hash refused": {sig: signWith(t, key, crypto.SHA384, blob), runs: all, want: ErrVerifyFailed},
		"not a signature":       {sig: []byte("c2ln"), runs: all, want: ErrVerifyFailed},
		"no bundle":             {sig: other, fail: map[string]error{"bundle": exit}, runs: all[:1], want: ErrVerifyFailed},
		"no public key":         {sig: other, fail: map[string]error{"public-key": exit}, runs: all[:3], want: ErrVerifyFailed},
		"timeout stops":         {sig: other, fail: map[string]error{"verify-blob": context.DeadlineExceeded}, runs: all[:2], want: ErrTimeout},
		"no binary stops":       {sig: other, fail: map[string]error{"verify-blob": exec.ErrNotFound}, runs: all[:2], want: ErrCosignNotFound},
		"later timeout stops":   {sig: other, fail: map[string]error{"verify exported": context.DeadlineExceeded}, runs: all, want: ErrTimeout},
		"later no binary stops": {sig: other, fail: map[string]error{"verify exported": exec.ErrNotFound}, runs: all, want: ErrCosignNotFound},
		"key export times out":  {sig: other, fail: map[string]error{"public-key": context.DeadlineExceeded}, runs: all[:3], want: ErrTimeout},
	} {
		rc := &refusingCosign{pub: pub, fail: tc.fail}
		var direct string
		c := New(withRunner(rc), WithDirectCheckNotice(func(h string) { direct = h }))
		err := c.VerifyBlob(context.Background(), ref, blob, tc.sig)
		if !errors.Is(err, tc.want) {
			t.Errorf("%s: err = %v, want %v", name, err, tc.want)
		}
		if direct != tc.direct {
			t.Errorf("%s: direct check reported %q, want %q", name, direct, tc.direct)
		}
		if !slices.Equal(rc.runs, tc.runs) {
			t.Errorf("%s: cosign runs = %v, want %v", name, rc.runs, tc.runs)
		}
		// An outage after a refusal must show, or it reads as a bad signature.
		if name == "no public key" && !strings.Contains(err.Error(), "refused at public-key") {
			t.Errorf("%s: later answer not reported: %v", name, err)
		}
	}
}

func TestVerifyBlob_TimeoutPerRun(t *testing.T) {
	t.Parallel()
	var deadlines []time.Time
	rc := &refusingCosign{pub: publicPEM(t, ecKey(t, elliptic.P256()).Public())}
	timed := runnerFunc(func(ctx context.Context, bin string, env []string, stdin []byte, args ...string) ([]byte, []byte, error) {
		deadline, _ := ctx.Deadline()
		deadlines = append(deadlines, deadline)
		time.Sleep(5 * time.Millisecond)
		return rc.run(ctx, bin, env, stdin, args...)
	})
	_ = New(withRunner(timed), WithTimeout(time.Minute)).VerifyBlob(context.Background(), "awskms:///alias/k", []byte("b"), []byte("c2ln"))
	if len(deadlines) != 4 {
		t.Fatalf("runs = %d, want 4", len(deadlines))
	}
	for i := 1; i < len(deadlines); i++ {
		if !deadlines[i].After(deadlines[i-1]) {
			t.Errorf("run %d shares the deadline of the one before", i+1)
		}
	}
}
