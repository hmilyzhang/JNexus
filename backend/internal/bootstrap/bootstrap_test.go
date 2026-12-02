package bootstrap

import (
	"bytes"
	"encoding/base64"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func pemBlock(body string) string {
	return "-----BEGIN CERTIFICATE-----\n" + body + "\n-----END CERTIFICATE-----\n"
}

// captureLogs routes the init log into a buffer for the test's duration.
func captureLogs(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	return &buf
}

func clearEnv(t *testing.T) {
	t.Helper()
	for _, s := range secrets {
		t.Setenv(s.env, "")
	}
	t.Setenv("SSL_CERT_FILE", "")
}

func testOptions(t *testing.T, dataDir string) Options {
	t.Helper()
	root := t.TempDir()
	sys := filepath.Join(root, "system-ca.pem")
	extra := filepath.Join(root, "cacerts")
	if err := os.WriteFile(sys, []byte(pemBlock("AAAA")), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(extra, 0o755); err != nil {
		t.Fatal(err)
	}
	return Options{
		DataDir:        dataDir,
		SystemCABundle: sys,
		ExtraCADir:     extra,
		FetchTimeout:   5 * time.Second,
	}
}

func assertNoTempLeftovers(t *testing.T, dir string) {
	t.Helper()
	left, _ := filepath.Glob(filepath.Join(dir, "*.tmp"))
	if len(left) != 0 {
		t.Fatalf("temporary files left behind: %v", left)
	}
}

func TestRunGeneratesAndPersists(t *testing.T) {
	clearEnv(t)
	logs := captureLogs(t)
	data := t.TempDir()

	if err := Run(testOptions(t, data)); err != nil {
		t.Fatalf("Run: %v", err)
	}
	aes, _ := base64.StdEncoding.DecodeString(os.Getenv("JNEXUS_AES_KEY"))
	if len(aes) != 32 {
		t.Fatalf("AES key must decode to 32 bytes, got %d", len(aes))
	}
	if got := len(os.Getenv("JNEXUS_JWT_SECRET")); got != 64 {
		t.Fatalf("JWT secret must be 64 chars (head -c 48 | base64), got %d", got)
	}
	if got := len(os.Getenv("GW_SECRET")); got != 32 {
		t.Fatalf("gateway secret must be exactly 32 chars (the gateway rejects other lengths), got %d", got)
	}
	// the entrypoint wrote generated secrets with a trailing newline
	for _, s := range secrets {
		b, err := os.ReadFile(filepath.Join(data, s.file))
		if err != nil {
			t.Fatalf("read %s: %v", s.file, err)
		}
		if string(b) != os.Getenv(s.env)+"\n" {
			t.Fatalf("%s not persisted in the generated format: %q", s.file, b)
		}
	}
	for _, want := range []string{"已生成AES 主密钥", "已生成JWT 密钥", "已生成RDP 网关密钥"} {
		if !strings.Contains(logs.String(), want) {
			t.Fatalf("log missing %q: %s", want, logs.String())
		}
	}
	assertNoTempLeftovers(t, data)
}

func TestSecretFilesAreOwnerOnly(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("permission bits do not apply on windows")
	}
	clearEnv(t)
	captureLogs(t)
	data := t.TempDir()
	if err := Run(testOptions(t, data)); err != nil {
		t.Fatalf("Run: %v", err)
	}
	for _, s := range secrets {
		fi, err := os.Stat(filepath.Join(data, s.file))
		if err != nil {
			t.Fatal(err)
		}
		if perm := fi.Mode().Perm(); perm != 0o600 {
			t.Errorf("%s has mode %o, want 600", s.file, perm)
		}
	}
}

// The restart path: no environment secrets, the files from the previous start
// are reused byte for byte and nothing is generated again.
func TestRunReusesStoredSecrets(t *testing.T) {
	clearEnv(t)
	data := t.TempDir()
	if err := Run(testOptions(t, data)); err != nil {
		t.Fatalf("first Run: %v", err)
	}
	want := map[string]string{}
	for _, s := range secrets {
		b, _ := os.ReadFile(filepath.Join(data, s.file))
		want[s.env] = string(b)
	}

	clearEnv(t)
	logs := captureLogs(t)
	if err := Run(testOptions(t, data)); err != nil {
		t.Fatalf("second Run: %v", err)
	}
	for _, s := range secrets {
		b, _ := os.ReadFile(filepath.Join(data, s.file))
		if string(b) != want[s.env] {
			t.Errorf("%s rewritten on restart", s.file)
		}
		if os.Getenv(s.env)+"\n" != want[s.env] {
			t.Errorf("%s not taken from the stored file", s.env)
		}
	}
	if strings.Contains(logs.String(), "已生成") {
		t.Errorf("restart generated a new secret:\n%s", logs.String())
	}
}

// Files written by the old shell entrypoint: `jnexus-server -genkey > file`
// and `head -c n /dev/urandom | base64 > file` end with a newline, a value
// supplied through the environment was persisted with printf (no newline).
func TestLegacyEntrypointFileFormats(t *testing.T) {
	clearEnv(t)
	logs := captureLogs(t)
	data := t.TempDir()
	fixtures := map[string]string{
		"aes_key":    base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{0xA1}, 32)) + "\n",
		"jwt_secret": strings.Repeat("j", 64) + "\n",
		"gw_secret":  strings.Repeat("g", 32) + "\n",
	}
	for name, content := range fixtures {
		// one of them without the trailing newline (env-provided style)
		if name == "gw_secret" {
			content = strings.TrimSpace(content)
		}
		if err := os.WriteFile(filepath.Join(data, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := Run(testOptions(t, data)); err != nil {
		t.Fatalf("Run: %v", err)
	}
	for _, s := range secrets {
		if got, want := os.Getenv(s.env), strings.TrimRight(fixtures[s.file], "\n"); got != want {
			t.Errorf("%s = %q, want %q", s.env, got, want)
		}
	}
	if strings.Contains(logs.String(), "已生成") {
		t.Errorf("legacy files were not reused:\n%s", logs.String())
	}
}

func TestEnvOverridesStoredFile(t *testing.T) {
	clearEnv(t)
	captureLogs(t)
	data := t.TempDir()
	if err := Run(testOptions(t, data)); err != nil {
		t.Fatalf("first Run: %v", err)
	}
	stored, _ := os.ReadFile(filepath.Join(data, "aes_key"))

	clearEnv(t)
	fromEnv := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{0xB2}, 32))
	t.Setenv("JNEXUS_AES_KEY", fromEnv)
	if err := Run(testOptions(t, data)); err != nil {
		t.Fatalf("second Run: %v", err)
	}
	if os.Getenv("JNEXUS_AES_KEY") != fromEnv {
		t.Errorf("environment value must win over the stored file")
	}
	if after, _ := os.ReadFile(filepath.Join(data, "aes_key")); !bytes.Equal(after, stored) {
		t.Errorf("an existing aes_key must not be rewritten when the value comes from the environment")
	}
}

func TestEnvPersistedWhenFileMissing(t *testing.T) {
	clearEnv(t)
	logs := captureLogs(t)
	data := t.TempDir()
	fromEnv := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{0xC3}, 32))
	t.Setenv("JNEXUS_AES_KEY", fromEnv)

	if err := Run(testOptions(t, data)); err != nil {
		t.Fatalf("Run: %v", err)
	}
	b, err := os.ReadFile(filepath.Join(data, "aes_key"))
	if err != nil {
		t.Fatal(err)
	}
	if string(b) != fromEnv {
		t.Errorf("env-provided key must be persisted verbatim (printf %%s, no newline), got %q", b)
	}
	if !strings.Contains(logs.String(), "已将环境变量提供的AES 主密钥持久化") {
		t.Errorf("log missing the persistence line: %s", logs.String())
	}
}

// An aes_key that exists but is empty means something destroyed the master
// key: generating a new one would silently make every stored credential
// undecryptable, so the start must stop instead.
func TestEmptyAESKeyFileRefused(t *testing.T) {
	clearEnv(t)
	captureLogs(t)
	data := t.TempDir()
	path := filepath.Join(data, "aes_key")
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}

	err := Run(testOptions(t, data))
	if err == nil || !strings.Contains(err.Error(), path) {
		t.Fatalf("expected a refusal naming %s, got %v", path, err)
	}
	if b, _ := os.ReadFile(path); len(b) != 0 {
		t.Errorf("the empty aes_key must not be overwritten, got %q", b)
	}
	if os.Getenv("JNEXUS_AES_KEY") != "" {
		t.Errorf("no key must be generated for an existing empty file")
	}
}

// Unlike the master key, the JWT and gateway secrets protect nothing at rest:
// an empty file just gets a fresh value, as the entrypoint did.
func TestEmptyNonCriticalSecretsRegenerate(t *testing.T) {
	clearEnv(t)
	captureLogs(t)
	data := t.TempDir()
	aes := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{0xD4}, 32)) + "\n"
	files := map[string]string{"aes_key": aes, "jwt_secret": "", "gw_secret": ""}
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(data, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := Run(testOptions(t, data)); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if os.Getenv("JNEXUS_AES_KEY")+"\n" != aes {
		t.Errorf("master key must stay the stored one")
	}
	if len(os.Getenv("JNEXUS_JWT_SECRET")) != 64 || len(os.Getenv("GW_SECRET")) != 32 {
		t.Errorf("empty jwt/gateway secrets must be regenerated, got %d/%d chars",
			len(os.Getenv("JNEXUS_JWT_SECRET")), len(os.Getenv("GW_SECRET")))
	}
}

func TestCABundleMergesExtraDir(t *testing.T) {
	clearEnv(t)
	captureLogs(t)
	data := t.TempDir()
	o := testOptions(t, data)
	files := map[string]string{"z.crt": pemBlock("ZZZZ"), "a.pem": pemBlock("AAAA"), "notes.txt": "not a cert"}
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(o.ExtraCADir, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Mkdir(filepath.Join(o.ExtraCADir, "nested"), 0o755); err != nil {
		t.Fatal(err)
	}

	if err := Run(o); err != nil {
		t.Fatalf("Run: %v", err)
	}
	bundlePath := filepath.Join(data, "ca-bundle.crt")
	if os.Getenv("SSL_CERT_FILE") != bundlePath {
		t.Fatalf("SSL_CERT_FILE = %q, want %q", os.Getenv("SSL_CERT_FILE"), bundlePath)
	}
	b, _ := os.ReadFile(bundlePath)
	// system bundle first, then the extra files in name order; .txt is ignored
	want := pemBlock("AAAA") + pemBlock("AAAA") + pemBlock("ZZZZ")
	if string(b) != want {
		t.Errorf("bundle = %q, want %q", b, want)
	}
	if _, err := os.Stat(filepath.Join(data, "extra-ca")); !os.IsNotExist(err) {
		t.Errorf("fetch directory must be cleaned up")
	}
}

// The entrypoint exported SSL_CERT_FILE whenever the merged file held a
// certificate, so with nothing extra to trust the bundle is a plain copy of the
// OS bundle (and a user-provided SSL_CERT_FILE never applied either).
func TestCABundleWithoutExtrasMirrorsSystemBundle(t *testing.T) {
	clearEnv(t)
	t.Setenv("SSL_CERT_FILE", "/somewhere/else.crt")
	captureLogs(t)
	data := t.TempDir()
	if err := Run(testOptions(t, data)); err != nil {
		t.Fatalf("Run: %v", err)
	}
	bundlePath := filepath.Join(data, "ca-bundle.crt")
	if os.Getenv("SSL_CERT_FILE") != bundlePath {
		t.Errorf("SSL_CERT_FILE = %q, want %q", os.Getenv("SSL_CERT_FILE"), bundlePath)
	}
	if b, _ := os.ReadFile(bundlePath); string(b) != pemBlock("AAAA") {
		t.Errorf("bundle = %q, want a copy of the OS bundle", b)
	}
}

// No OS bundle and nothing extra: there is nothing to point at, and unlike a
// failed secret this must not stop the server from starting.
func TestCABundleSkippedWithoutSystemBundle(t *testing.T) {
	clearEnv(t)
	captureLogs(t)
	data := t.TempDir()
	o := testOptions(t, data)
	o.SystemCABundle = filepath.Join(t.TempDir(), "missing.pem")

	if err := Run(o); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if os.Getenv("SSL_CERT_FILE") != "" {
		t.Errorf("SSL_CERT_FILE must stay unset, got %q", os.Getenv("SSL_CERT_FILE"))
	}
	if _, err := os.Stat(filepath.Join(data, "ca-bundle.crt")); !os.IsNotExist(err) {
		t.Errorf("no bundle must be written when it would be empty")
	}
}

func TestCABundleFetchesURLs(t *testing.T) {
	clearEnv(t)
	logs := captureLogs(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/ca.crt" {
			_, _ = w.Write([]byte(pemBlock("FFFF")))
			return
		}
		_, _ = w.Write([]byte("<html>404</html>")) // an error page is never trusted
	}))
	t.Cleanup(srv.Close)
	dead := httptest.NewServer(http.HandlerFunc(nil))
	dead.Close()

	data := t.TempDir()
	o := testOptions(t, data)
	o.CAURLs = strings.Join([]string{srv.URL + "/ca.crt", srv.URL + "/missing", dead.URL + "/ca.crt", ";,,", " "}, ",;")
	if err := Run(o); err != nil {
		t.Fatalf("Run: %v", err)
	}
	b, _ := os.ReadFile(filepath.Join(data, "ca-bundle.crt"))
	if want := pemBlock("AAAA") + pemBlock("FFFF"); string(b) != want {
		t.Errorf("bundle = %q, want %q", b, want)
	}
	for _, want := range []string{"已从 " + srv.URL + "/ca.crt 获取内部 CA 证书", "/missing", dead.URL + "/ca.crt"} {
		if !strings.Contains(logs.String(), want) {
			t.Errorf("log missing %q: %s", want, logs.String())
		}
	}
}

func TestAppendPEMKeepsBlocksApart(t *testing.T) {
	var buf bytes.Buffer
	appendPEM(&buf, []byte("-----END CERTIFICATE-----")) // no trailing newline
	appendPEM(&buf, []byte(pemBlock("BBBB")))
	if got, want := buf.String(), "-----END CERTIFICATE-----\n"+pemBlock("BBBB"); got != want {
		t.Errorf("appendPEM = %q, want %q", got, want)
	}
}

func TestSplitURLs(t *testing.T) {
	got := splitURLs(" a, b;c\nd\t, e ")
	if strings.Join(got, "|") != "a|b|c|d|e" {
		t.Errorf("splitURLs = %q", got)
	}
}

func TestOptionsFromEnvDefaults(t *testing.T) {
	for _, k := range []string{"JNEXUS_DATA_DIR", "EXTRA_CA_DIR", "JNEXUS_TRUST_CA_URL"} {
		t.Setenv(k, "")
	}
	o := OptionsFromEnv()
	if o.DataDir != "/app/data" || o.ExtraCADir != "/cacerts" || o.FetchTimeout != 15*time.Second {
		t.Errorf("defaults = %+v", o)
	}
	t.Setenv("JNEXUS_DATA_DIR", "/x/data")
	if OptionsFromEnv().DataDir != "/x/data" {
		t.Errorf("JNEXUS_DATA_DIR must override the default")
	}
}
