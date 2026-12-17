package nacos

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/ravenmk2/muxcat/internal/output"
)

// apiV3 adapts the Nacos 3.x OpenAPI (server port only, never the console
// port). All answers are envelopes {code,message,data}; decodeData
// unwraps them. Parameter names are groupName/namespaceId (the 2.x "group"
// is rejected with 400), and the namespace id is always passed explicitly
// — the admin side misbehaves on an empty value.
type apiV3 struct{ c *client }

func (a apiV3) configGet(ctx context.Context, dataID, group, namespace string) (string, string, error) {
	// The client-facing read endpoint works anonymously.
	r, err := a.c.send(ctx, http.MethodGet, "/nacos/v3/client/cs/config", url.Values{
		"dataId":      {dataID},
		"groupName":   {group},
		"namespaceId": {namespace},
	}, nil, nil)
	if err != nil {
		return "", "", err
	}
	v, err := a.c.decodeData(r.body)
	if err != nil {
		// A missing config is HTTP 200 with envelope code 20004 — map it
		// to the same not-found shape as the 2.x 404.
		if msg := output.ToError(err).Message; strings.Contains(msg, "20004") || strings.Contains(msg, "resource not found") {
			return "", "", configNotFound(dataID, group, namespace)
		}
		return "", "", err
	}
	// The 3.x envelope data is an object carrying the content and its
	// server-reported format (not a bare string like 2.x).
	switch d := v.(type) {
	case string:
		return d, "", nil
	case map[string]any:
		if s, ok := d["content"].(string); ok {
			return s, strOf(d, "contentType", "type"), nil
		}
	}
	return "", "", output.NewError(output.CodeQueryError,
		"unexpected config get response", "")
}

// configNotFound is the shared missing-config error: QUERY_ERROR with the
// addressing hint (same classification as a 404).
func configNotFound(dataID, group, namespace string) *output.Error {
	return output.NewError(output.CodeQueryError,
		fmt.Sprintf("config not found: %s (%s, %s)", dataID, group, namespace),
		"check the addressing triple: dataId, group (-g, default DEFAULT_GROUP) and namespace (--namespace, default public)")
}

// configType is never reached on 3.x: the client read endpoint always
// reports the contentType.
func (a apiV3) configType(context.Context, string, string, string) string { return "" }

func (a apiV3) configPublish(ctx context.Context, dataID, group, namespace, content, contentType string) error {
	params := url.Values{
		"dataId":      {dataID},
		"groupName":   {group},
		"namespaceId": {namespace},
		"content":     {content},
	}
	if contentType != "" {
		params.Set("type", contentType)
	}
	r, err := a.c.send(ctx, http.MethodPost, "/nacos/v3/admin/cs/config", params, nil, nil)
	if err != nil {
		return err
	}
	return a.c.writeOK(r.body)
}

func (a apiV3) configDelete(ctx context.Context, dataID, group, namespace string) error {
	r, err := a.c.send(ctx, http.MethodDelete, "/nacos/v3/admin/cs/config", url.Values{
		"dataId":      {dataID},
		"groupName":   {group},
		"namespaceId": {namespace},
	}, nil, nil)
	if err != nil {
		return err
	}
	return a.c.writeOK(r.body)
}

func (a apiV3) configList(ctx context.Context, dataID, group, namespace string, pageNo, pageSize int) (*listPage, error) {
	r, err := a.c.send(ctx, http.MethodGet, "/nacos/v3/admin/cs/config/list", url.Values{
		"search":      {"blur"},
		"dataId":      {blurPattern(dataID)},
		"groupName":   {group},
		"namespaceId": {namespace},
		"pageNo":      {strconv.Itoa(pageNo)},
		"pageSize":    {strconv.Itoa(pageSize)},
	}, nil, nil)
	if err != nil {
		return nil, err
	}
	v, err := a.c.decodeData(r.body)
	if err != nil {
		return nil, err
	}
	m, ok := v.(map[string]any)
	if !ok {
		return nil, output.NewError(output.CodeQueryError,
			"unexpected config list response", "")
	}
	return parseConfigPage(m, "", group)
}

func (a apiV3) serviceList(ctx context.Context, namespace, group string, pageNo, pageSize int) (*listPage, error) {
	params := url.Values{
		"pageNo":      {strconv.Itoa(pageNo)},
		"pageSize":    {strconv.Itoa(pageSize)},
		"namespaceId": {namespace},
	}
	if group != "" {
		params.Set("groupName", group)
	}
	r, err := a.c.send(ctx, http.MethodGet, "/nacos/v3/admin/ns/service/list", params, nil, nil)
	if err != nil {
		return nil, err
	}
	v, err := a.c.decodeData(r.body)
	if err != nil {
		return nil, err
	}
	m, ok := v.(map[string]any)
	if !ok {
		return nil, output.NewError(output.CodeQueryError,
			"unexpected service list response", "")
	}
	return parseServicePage(m, group)
}

func (a apiV3) serviceDetail(ctx context.Context, service, group, namespace string) (any, error) {
	r, err := a.c.send(ctx, http.MethodGet, "/nacos/v3/admin/ns/service", url.Values{
		"serviceName": {service},
		"groupName":   {group},
		"namespaceId": {namespace},
	}, nil, nil)
	if err != nil {
		return nil, err
	}
	return a.c.decodeData(r.body)
}

func (a apiV3) instanceList(ctx context.Context, service, group, namespace string) ([]instanceInfo, error) {
	// The client-facing read endpoint works anonymously.
	r, err := a.c.send(ctx, http.MethodGet, "/nacos/v3/client/ns/instance/list", url.Values{
		"serviceName": {service},
		"groupName":   {group},
		"namespaceId": {namespace},
	}, nil, nil)
	if err != nil {
		return nil, err
	}
	v, err := a.c.decodeData(r.body)
	if err != nil {
		return nil, err
	}
	// The 3.x instance list data is a bare hosts array.
	if hosts, ok := v.([]any); ok {
		return parseHosts(hosts)
	}
	m, ok := v.(map[string]any)
	if !ok {
		return nil, output.NewError(output.CodeQueryError,
			"unexpected instance list response", "")
	}
	return parseHosts(m["hosts"])
}

func (a apiV3) namespaceList(ctx context.Context) ([]namespaceInfo, error) {
	r, err := a.c.send(ctx, http.MethodGet, "/nacos/v3/admin/core/namespace/list", nil, nil, nil)
	if err != nil {
		return nil, err
	}
	v, err := a.c.decodeData(r.body)
	if err != nil {
		return nil, err
	}
	return parseNamespaces(v)
}

// namespaceCreate creates a namespace via the admin API (NamespaceForm:
// namespaceId/namespaceName/namespaceDesc).
func (a apiV3) namespaceCreate(ctx context.Context, id, name, desc string) error {
	r, err := a.c.send(ctx, http.MethodPost, "/nacos/v3/admin/core/namespace", url.Values{
		"namespaceId":   {id},
		"namespaceName": {name},
		"namespaceDesc": {desc},
	}, nil, nil)
	if err != nil {
		return err
	}
	return a.c.writeOK(r.body)
}

// namespaceUpdate edits a namespace's show name/description.
func (a apiV3) namespaceUpdate(ctx context.Context, id, name, desc string) error {
	r, err := a.c.send(ctx, http.MethodPut, "/nacos/v3/admin/core/namespace", url.Values{
		"namespaceId":   {id},
		"namespaceName": {name},
		"namespaceDesc": {desc},
	}, nil, nil)
	if err != nil {
		return err
	}
	return a.c.writeOK(r.body)
}
