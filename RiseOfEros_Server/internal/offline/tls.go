// Package offline 提供离线服务端（本地回放）使用的自签证书与 HTTP 接口。
package offline

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"fmt"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"time"
)

// CertHosts 是本地证书需要覆盖的域名（客户端访问的 CDN / SDK / 游戏 API / 门户）。
var CertHosts = []string{
	"api-sdk.pinkcore.net",
	"5x0x1-api-heros.pinkcore.net",
	"api-sermo.pinkcore.net",
	"cdn-aussetzen-heros.pinkcore.net",
	"heros-download.pinkcore.net",
	"ojfn.hzrmzz.com",
	"sadpki-portal-v2.ebuajk.com",
	"ocf.ebuajk.com",
	"localhost",
}

// LoadOrCreateTLS 在 certDir 下加载或生成自签 CA 与服务器证书，返回 TLS 配置。
// 若证书缺失、损坏、不配对、过期或 SAN 不完整，会自动重新生成一套自洽证书。
// 生成的 ca.pem 可导入 Windows「受信任的根证书颁发机构」。
func LoadOrCreateTLS(certDir string) (*tls.Config, error) {
	if err := os.MkdirAll(certDir, 0o755); err != nil {
		return nil, err
	}
	caCertPath := filepath.Join(certDir, "ca.pem")
	caKeyPath := filepath.Join(certDir, "ca.key")
	srvCertPath := filepath.Join(certDir, "server.pem")
	srvKeyPath := filepath.Join(certDir, "server.key")

	if err := validateCertSet(caCertPath, caKeyPath, srvCertPath, srvKeyPath); err != nil {
		if genErr := generateCerts(caCertPath, caKeyPath, srvCertPath, srvKeyPath); genErr != nil {
			return nil, fmt.Errorf("regenerate certs after validation failure (%v): %w", err, genErr)
		}
		if verr := validateCertSet(caCertPath, caKeyPath, srvCertPath, srvKeyPath); verr != nil {
			return nil, fmt.Errorf("regenerated certs invalid: %w", verr)
		}
	}
	pair, err := tls.LoadX509KeyPair(srvCertPath, srvKeyPath)
	if err != nil {
		return nil, fmt.Errorf("load server cert: %w", err)
	}
	return &tls.Config{
		Certificates: []tls.Certificate{pair},
		MinVersion:   tls.VersionTLS12,
		NextProtos:   []string{"h2", "http/1.1"},
	}, nil
}

// validateCertSet 验证四件套存在、可解析、密钥匹配、有效期覆盖当前时间、
// 服务器证书由本地 CA 签发且 SAN 覆盖所有所需域名与回环地址。
func validateCertSet(caCertPath, caKeyPath, srvCertPath, srvKeyPath string) error {
	for _, p := range []string{caCertPath, caKeyPath, srvCertPath, srvKeyPath} {
		st, err := os.Stat(p)
		if err != nil {
			return fmt.Errorf("cert file %s: %w", filepath.Base(p), err)
		}
		if st.Size() == 0 {
			return fmt.Errorf("cert file %s is empty", filepath.Base(p))
		}
	}
	caPEM, err := os.ReadFile(caCertPath)
	if err != nil {
		return err
	}
	caBlock, _ := pem.Decode(caPEM)
	if caBlock == nil || caBlock.Type != "CERTIFICATE" {
		return fmt.Errorf("invalid ca.pem")
	}
	caCert, err := x509.ParseCertificate(caBlock.Bytes)
	if err != nil {
		return fmt.Errorf("parse ca.pem: %w", err)
	}
	if !caCert.IsCA {
		return fmt.Errorf("ca.pem is not a CA certificate")
	}
	caKeyPEM, err := os.ReadFile(caKeyPath)
	if err != nil {
		return err
	}
	caKeyBlock, _ := pem.Decode(caKeyPEM)
	if caKeyBlock == nil {
		return fmt.Errorf("invalid ca.key")
	}
	caKey, err := x509.ParseECPrivateKey(caKeyBlock.Bytes)
	if err != nil {
		return fmt.Errorf("parse ca.key: %w", err)
	}
	caPub, ok := caCert.PublicKey.(*ecdsa.PublicKey)
	if !ok || !caPub.Equal(&caKey.PublicKey) {
		return fmt.Errorf("ca.pem and ca.key do not match")
	}
	now := time.Now()
	if now.Before(caCert.NotBefore) || now.After(caCert.NotAfter) {
		return fmt.Errorf("ca.pem outside validity window")
	}
	if _, err := tls.LoadX509KeyPair(srvCertPath, srvKeyPath); err != nil {
		return fmt.Errorf("server key pair: %w", err)
	}
	srvPEM, err := os.ReadFile(srvCertPath)
	if err != nil {
		return err
	}
	srvBlock, _ := pem.Decode(srvPEM)
	if srvBlock == nil || srvBlock.Type != "CERTIFICATE" {
		return fmt.Errorf("invalid server.pem")
	}
	srvCert, err := x509.ParseCertificate(srvBlock.Bytes)
	if err != nil {
		return fmt.Errorf("parse server.pem: %w", err)
	}
	if now.Before(srvCert.NotBefore) || now.After(srvCert.NotAfter) {
		return fmt.Errorf("server.pem outside validity window")
	}
	if err := srvCert.CheckSignatureFrom(caCert); err != nil {
		return fmt.Errorf("server.pem not signed by ca.pem: %w", err)
	}
	hasServerAuth := false
	for _, eku := range srvCert.ExtKeyUsage {
		if eku == x509.ExtKeyUsageServerAuth {
			hasServerAuth = true
		}
	}
	if !hasServerAuth {
		return fmt.Errorf("server.pem missing serverAuth EKU")
	}
	dns := map[string]bool{}
	for _, n := range srvCert.DNSNames {
		dns[n] = true
	}
	for _, want := range CertHosts {
		if !dns[want] {
			return fmt.Errorf("server.pem missing DNS SAN %s", want)
		}
	}
	hasV4, hasV6 := false, false
	for _, ip := range srvCert.IPAddresses {
		if ip.Equal(net.ParseIP("127.0.0.1")) {
			hasV4 = true
		}
		if ip.Equal(net.ParseIP("::1")) {
			hasV6 = true
		}
	}
	if !hasV4 || !hasV6 {
		return fmt.Errorf("server.pem missing loopback IP SAN")
	}
	return nil
}

func generateCerts(caCertPath, caKeyPath, srvCertPath, srvKeyPath string) error {
	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return err
	}
	caTmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(time.Now().UnixNano()),
		Subject:               pkix.Name{CommonName: "RiseOfEros Offline Local CA", Organization: []string{"REros-Offline"}},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().AddDate(10, 0, 0),
		IsCA:                  true,
		BasicConstraintsValid: true,
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign | x509.KeyUsageDigitalSignature,
	}
	caDER, err := x509.CreateCertificate(rand.Reader, caTmpl, caTmpl, &caKey.PublicKey, caKey)
	if err != nil {
		return err
	}
	caCert, err := x509.ParseCertificate(caDER)
	if err != nil {
		return err
	}

	srvKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return err
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 120))
	if err != nil {
		return err
	}
	srvTmpl := &x509.Certificate{
		SerialNumber: serial,
		Subject:      pkix.Name{CommonName: "api-sdk.pinkcore.net", Organization: []string{"REros-Offline"}},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().AddDate(10, 0, 0),
		KeyUsage:     x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		DNSNames:     CertHosts,
		IPAddresses:  []net.IP{net.ParseIP("127.0.0.1"), net.ParseIP("::1")},
	}
	srvDER, err := x509.CreateCertificate(rand.Reader, srvTmpl, caCert, &srvKey.PublicKey, caKey)
	if err != nil {
		return err
	}

	if err := writePEM(caCertPath, "CERTIFICATE", caDER); err != nil {
		return err
	}
	if err := writeECKey(caKeyPath, caKey); err != nil {
		return err
	}
	if err := writePEM(srvCertPath, "CERTIFICATE", srvDER); err != nil {
		return err
	}
	return writeECKey(srvKeyPath, srvKey)
}

func writePEM(path, typ string, der []byte) error {
	data := pem.EncodeToMemory(&pem.Block{Type: typ, Bytes: der})
	return writeAtomicFile(filepath.Dir(path), path, data)
}

func writeECKey(path string, key *ecdsa.PrivateKey) error {
	der, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		return err
	}
	return writePEM(path, "EC PRIVATE KEY", der)
}
