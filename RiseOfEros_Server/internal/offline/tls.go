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
	"ojfn.hzrmzz.com",
	"sadpki-portal-v2.ebuajk.com",
	"ocf.ebuajk.com",
	"localhost",
}

// LoadOrCreateTLS 在 certDir 下加载或生成自签 CA 与服务器证书，返回 TLS 配置。
// 生成的 ca.pem 可导入 Windows「受信任的根证书颁发机构」。
func LoadOrCreateTLS(certDir string) (*tls.Config, error) {
	if err := os.MkdirAll(certDir, 0o755); err != nil {
		return nil, err
	}
	caCertPath := filepath.Join(certDir, "ca.pem")
	caKeyPath := filepath.Join(certDir, "ca.key")
	srvCertPath := filepath.Join(certDir, "server.pem")
	srvKeyPath := filepath.Join(certDir, "server.key")

	if _, err := os.Stat(srvCertPath); err != nil {
		if err := generateCerts(caCertPath, caKeyPath, srvCertPath, srvKeyPath); err != nil {
			return nil, err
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
	return os.WriteFile(path, data, 0o644)
}

func writeECKey(path string, key *ecdsa.PrivateKey) error {
	der, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		return err
	}
	return writePEM(path, "EC PRIVATE KEY", der)
}
