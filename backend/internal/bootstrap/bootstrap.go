// JNexus Ops Platform — By JJ Zhang, Version 1.0

// Package bootstrap performs the container start-up setup that deploy/entrypoint.sh
// used to do: resolve and persist the runtime secrets and build the CA trust
// bundle. The runtime image is a scratch image without a shell, so the server
// does this itself (-init) before it starts listening.
package bootstrap

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode"

	"jnexus/internal/model"
)

// Options describes one bootstrap run.
type Options struct {
	DataDir        string        // secrets and the CA bundle live here
	SystemCABundle string        // OS trust bundle the merged bundle starts from
	ExtraCADir     string        // user-provided .crt/.pem files (may not exist)
	CAURLs         string        // URLs to fetch extra CAs from (space/comma/semicolon separated)
	FetchTimeout   time.Duration // per-URL timeout for CA downloads
}

// OptionsFromEnv fills Options from the same variables the shell entrypoint read.
func OptionsFromEnv() Options {
	o := Options{
		DataDir:        os.Getenv("JNEXUS_DATA_DIR"),
		SystemCABundle: "/etc/ssl/certs/ca-certificates.crt",
		ExtraCADir:     os.Getenv("EXTRA_CA_DIR"),
		CAURLs:         os.Getenv("JNEXUS_TRUST_CA_URL"),
		FetchTimeout:   15 * time.Second,
	}
	if o.DataDir == "" {
		o.DataDir = "/app/data"
	}
	if o.ExtraCADir == "" {
		o.ExtraCADir = "/cacerts"
	}
	return o
}

// secret describes one runtime secret and how it is resolved.
type secret struct {
	env, file, label string
	generate         func() string
	// refuseEmpty: an existing but empty file aborts the start instead of
	// generating a fresh value. Regenerating the AES master key would leave
	// every stored credential undecryptable, so that case must never be silent.
	refuseEmpty bool
}

var secrets = []secret{
	{env: "JNEXUS_AES_KEY", file: "aes_key", label: "AES 主密钥", generate: model.GenAESKey, refuseEmpty: true},
	{env: "JNEXUS_JWT_SECRET", file: "jwt_secret", label: "JWT 密钥", generate: func() string { return randomBase64(48) }},
	{env: "GW_SECRET", file: "gw_secret", label: "RDP 网关密钥", generate: func() string { return randomBase64(24) }},
}

// randomBase64 returns n random bytes base64-encoded (the entrypoint's
// `head -c n /dev/urandom | base64` format; n = 24 gives the 32-character key
// the RDP gateway expects).
func randomBase64(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return base64.StdEncoding.EncodeToString(b)
}

// Run resolves the secrets and the CA bundle. Every failure it returns is one
// the old entrypoint's `set -e` also stopped on (unusable data directory, an
// empty master key file); unreachable CA URLs are warnings only, as before.
func Run(o Options) error {
	if err := os.MkdirAll(o.DataDir, 0o755); err != nil {
		return fmt.Errorf("创建数据目录失败: %w", err)
	}
	for _, s := range secrets {
		if err := resolveSecret(s, o.DataDir); err != nil {
			return err
		}
	}
	return buildCABundle(o)
}

// resolveSecret makes the secret available through its environment variable,
// following the entrypoint's precedence: environment variable > existing file >
// newly generated. A generated value is always persisted; a value that came
// from the environment is persisted only while the file does not exist yet.
func resolveSecret(s secret, dataDir string) error {
	path := filepath.Join(dataDir, s.file)
	value := os.Getenv(s.env)
	stored, err := os.ReadFile(path)
	switch {
	case err == nil:
		// $(cat file) never returned trailing newlines: they are not part of the secret
		if value == "" {
			value = strings.TrimRight(string(stored), "\r\n")
		}
	case errors.Is(err, fs.ErrNotExist):
	default:
		return fmt.Errorf("读取 %s 失败: %w", path, err)
	}

	if value == "" {
		if err == nil && s.refuseEmpty {
			return fmt.Errorf("%s 已存在但内容为空，已停止启动：生成新密钥会使已加密的数据无法解密。请从备份恢复该文件；确认数据无需保留后可删除它再启动", path)
		}
		value = s.generate()
		if err := writeFileAtomic(path, value+"\n"); err != nil {
			return fmt.Errorf("保存 %s 失败: %w", path, err)
		}
		log.Printf("[init] 已生成%s并保存到 %s", s.label, path)
	} else if err != nil {
		if werr := writeFileAtomic(path, value); werr != nil {
			// the value is in the environment, so the server can still run
			log.Printf("[init] 警告: 无法将环境变量提供的%s持久化到 %s: %v", s.label, path, werr)
		} else {
			log.Printf("[init] 已将环境变量提供的%s持久化到 %s", s.label, path)
		}
	}
	return os.Setenv(s.env, value)
}

// writeFileAtomic writes content through a temporary file so an interrupted
// start can never leave a truncated (empty) secret behind.
func writeFileAtomic(path, content string) error {
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, []byte(content), 0o600); err != nil {
		os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		os.Remove(tmp)
		return err
	}
	return nil
}

const maxCASize = 1 << 20 // one certificate bundle is a few KB; refuse anything wildly larger

// buildCABundle merges the OS trust bundle, the extra CA directory and the
// fetched certificates into <data>/ca-bundle.crt and points SSL_CERT_FILE at it.
// Like the entrypoint it does so whenever the merged file holds a certificate -
// with nothing extra to trust that is a plain copy of the OS bundle. Only when
// there is no readable OS bundle and nothing extra is the variable left alone.
func buildCABundle(o Options) error {
	if o.FetchTimeout <= 0 {
		o.FetchTimeout = 15 * time.Second
	}
	fetchDir := filepath.Join(o.DataDir, "extra-ca")
	if err := os.MkdirAll(fetchDir, 0o755); err != nil {
		return fmt.Errorf("创建目录失败: %w", err)
	}
	defer os.RemoveAll(fetchDir)

	for i, u := range splitURLs(o.CAURLs) {
		dst := filepath.Join(fetchDir, fmt.Sprintf("ca-%d.crt", i+1))
		if err := fetchCA(u, dst, o.FetchTimeout); err != nil {
			log.Printf("[init] 警告: 从 %s 获取证书失败或内容不是 PEM，已忽略（%v）", u, err)
			continue
		}
		log.Printf("[init] 已从 %s 获取内部 CA 证书", u)
	}

	var bundle bytes.Buffer
	if b, err := os.ReadFile(o.SystemCABundle); err == nil {
		appendPEM(&bundle, b)
	} else {
		log.Printf("[init] 警告: 无法读取系统信任根 %s，合并包将只包含额外提供的证书: %v", o.SystemCABundle, err)
	}
	for _, dir := range []string{o.ExtraCADir, fetchDir} {
		for _, p := range pemFiles(dir) {
			b, err := os.ReadFile(p)
			if err != nil {
				continue
			}
			appendPEM(&bundle, b)
		}
	}
	if !bytes.Contains(bundle.Bytes(), []byte("BEGIN CERTIFICATE")) {
		return nil
	}
	bundlePath := filepath.Join(o.DataDir, "ca-bundle.crt")
	if err := writeFileAtomic(bundlePath, bundle.String()); err != nil {
		return fmt.Errorf("保存 CA 信任包失败: %w", err)
	}
	if err := os.Setenv("SSL_CERT_FILE", bundlePath); err != nil {
		return err
	}
	log.Printf("[init] CA bundle merged: %s", bundlePath)
	return nil
}

// appendPEM adds part to the bundle, keeping a newline between PEM blocks when
// the previous part does not end with one (a glued line would break the next block).
func appendPEM(bundle *bytes.Buffer, part []byte) {
	if bundle.Len() > 0 && !bytes.HasSuffix(bundle.Bytes(), []byte("\n")) {
		bundle.WriteByte('\n')
	}
	bundle.Write(part)
	if len(part) > 0 && !bytes.HasSuffix(part, []byte("\n")) {
		bundle.WriteByte('\n')
	}
}

// pemFiles lists the .crt/.pem files of dir in name order (an unreadable
// directory simply yields nothing, like the entrypoint's `2>/dev/null`).
func pemFiles(dir string) []string {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var out []string
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		if ext := filepath.Ext(e.Name()); ext == ".crt" || ext == ".pem" {
			out = append(out, filepath.Join(dir, e.Name()))
		}
	}
	return out
}

// splitURLs splits the URL list on commas, semicolons and whitespace.
func splitURLs(s string) []string {
	return strings.FieldsFunc(s, func(r rune) bool {
		return r == ',' || r == ';' || unicode.IsSpace(r)
	})
}

// fetchCA downloads a PEM certificate over HTTP(S) into dst. The content must
// be a PEM certificate: an HTML error page is never trusted.
func fetchCA(rawURL, dst string, timeout time.Duration) error {
	u, err := url.Parse(rawURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") {
		return errors.New("不是 http/https 地址")
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxCASize+1))
	if err != nil {
		return err
	}
	if len(body) > maxCASize {
		return errors.New("内容过大")
	}
	if !bytes.Contains(body, []byte("BEGIN CERTIFICATE")) {
		return errors.New("内容不是 PEM 证书")
	}
	return os.WriteFile(dst, body, 0o600)
}
