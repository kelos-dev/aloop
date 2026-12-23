package console

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// KelosMetadataConfig enables a separate, read-only Kubernetes metadata lookup.
// TokenFile must point to a dedicated token with list access to Sessions.
// CAFile is optional when the API server uses a publicly trusted certificate.
type KelosMetadataConfig struct {
	Origin    string `json:"origin"`
	TokenFile string `json:"token_file"`
	CAFile    string `json:"ca_file,omitempty"`
}

type kelosMetadata struct {
	endpoint, namespace, tokenFile string
	client                         http.Client
}

func newKelosMetadata(cfg KelosMetadataConfig, namespace string) (*kelosMetadata, error) {
	if !validKelosOrigin(cfg.Origin, false) || !filepath.IsAbs(cfg.TokenFile) {
		return nil, errors.New("Kelos metadata requires a Kubernetes HTTPS origin and an absolute token_file path")
	}
	tlsConfig := &tls.Config{}
	if cfg.CAFile != "" {
		pem, err := os.ReadFile(cfg.CAFile)
		tlsConfig.RootCAs = x509.NewCertPool()
		if err != nil || !tlsConfig.RootCAs.AppendCertsFromPEM(pem) {
			return nil, errors.New("invalid Kelos metadata ca_file")
		}
	}
	return &kelosMetadata{
		endpoint:  cfg.Origin + "/apis/kelos.dev/v1alpha2/namespaces/" + namespace + "/sessions",
		namespace: namespace, tokenFile: cfg.TokenFile, client: kelosHTTPClient(tlsConfig, 2),
	}, nil
}

type kelosMetadataList struct {
	Kind, APIVersion string
	Metadata         struct{ Continue string }
	Items            []struct {
		Metadata struct {
			Namespace, UID string
			Annotations    map[string]string
		}
	}
}

func (m *kelosMetadata) managers(ctx context.Context) (map[string]string, error) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	// Projected service account tokens rotate independently of the dashboard.
	data, err := os.ReadFile(m.tokenFile)
	token := strings.TrimSpace(string(data))
	if err != nil || token == "" {
		return nil, kelosFailure(ctx, "metadata", nil, "token_file")
	}

	managers := make(map[string]string)
	query := url.Values{"limit": {"100"}}
	var budget int64 = 4 << 20
	for range 4 {
		req, err := http.NewRequestWithContext(ctx, "GET", m.endpoint+"?"+query.Encode(), nil)
		if err != nil {
			return nil, err
		}
		// Never offer a fallback to full Session objects.
		req.Header.Set("Accept", "application/json;as=PartialObjectMetadataList;g=meta.k8s.io;v=v1")
		req.Header.Set("Authorization", "Bearer "+token)
		resp, err := m.client.Do(req)
		if err != nil {
			return nil, kelosFailure(ctx, "metadata", resp, proxyFailure(err))
		}
		if resp.StatusCode != http.StatusOK {
			resp.Body.Close()
			return nil, kelosFailure(ctx, "metadata", resp, "status")
		}
		var list kelosMetadataList
		reader := &io.LimitedReader{R: resp.Body, N: budget + 1}
		decoder := json.NewDecoder(reader)
		valid := decoder.Decode(&list) == nil && decoder.Decode(new(any)) == io.EOF
		resp.Body.Close()
		budget = reader.N - 1
		if !valid || budget < 0 || list.APIVersion != "meta.k8s.io/v1" || list.Kind != "PartialObjectMetadataList" || list.Items == nil || len(list.Items) > 100 {
			return nil, kelosFailure(ctx, "metadata", resp, "invalid_list")
		}
		for _, item := range list.Items {
			meta := item.Metadata
			if meta.Namespace != m.namespace || meta.UID == "" {
				return nil, kelosFailure(ctx, "metadata", resp, "invalid_session")
			}
			if manager := meta.Annotations["kelos.dev/manager-uid"]; manager != "" {
				managers[meta.UID] = manager
			}
		}
		if list.Metadata.Continue == "" {
			return managers, nil
		}
		query.Set("continue", list.Metadata.Continue)
	}
	return nil, kelosFailure(ctx, "metadata", nil, "page_limit")
}
