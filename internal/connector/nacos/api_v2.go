package nacos

import (
	"context"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	"github.com/ravenmk2/muxcat/internal/output"
)

// apiV2 adapts the Nacos 2.x OpenAPI: v2 config endpoints first with a v1
// fallback, v1 naming/console endpoints elsewhere. The public namespace is
// addressed by an empty namespace id on this API generation.
type apiV2 struct{ c *client }

// ns2 maps the public namespace to the empty id 2.x expects.
func ns2(namespace string) string {
	if namespace == "public" {
		return ""
	}
	return namespace
}

// ns2Display maps the empty namespace id back to public for display.
func ns2Display(namespace string) string {
	if namespace == "" {
		return "public"
	}
	return namespace
}

// blurPattern turns a plain filter into a blur-search pattern: Nacos blur
// search is wildcard-based (* and ?), not substring, so a bare filter is
// wrapped with * on both sides; patterns already carrying wildcards pass
// through unchanged.
func blurPattern(s string) string {
	if s == "" || strings.ContainsAny(s, "*?") {
		return s
	}
	return "*" + s + "*"
}

func (a apiV2) configGet(ctx context.Context, dataID, group, namespace string) (string, string, error) {
	r, err := a.c.send(ctx, http.MethodGet, "/nacos/v2/cs/config", url.Values{
		"dataId":      {dataID},
		"group":       {group},
		"namespaceId": {ns2(namespace)},
	}, nil, nil)
	if err != nil && r != nil && r.status == http.StatusNotFound {
		// v1 fallback: older 2.x servers without the v2 config endpoint.
		// A 404 here means the config itself does not exist and is
		// reported as-is.
		r1, err1 := a.c.send(ctx, http.MethodGet, "/nacos/v1/cs/configs", url.Values{
			"dataId": {dataID},
			"group":  {group},
			"tenant": {ns2(namespace)},
		}, nil, nil)
		if err1 != nil {
			return "", "", err1
		}
		return string(r1.body), "", nil
	}
	if err != nil {
		return "", "", err
	}
	v, err := a.c.decodeData(r.body)
	if err != nil {
		return "", "", err
	}
	if s, ok := v.(string); ok {
		return s, "", nil
	}
	return "", "", output.NewError(output.CodeQueryError,
		"unexpected config get response", "")
}

// writeOK interprets a publish/delete response: the v2 envelope
// ({code:0,...,data:true}), or the v1 bare "true"/"false".
func (c *client) writeOK(body []byte) error {
	v, err := c.decodeData(body)
	if err != nil {
		return err
	}
	switch t := v.(type) {
	case bool:
		if t {
			return nil
		}
	case string:
		if strings.TrimSpace(t) == "true" {
			return nil
		}
	}
	return output.NewError(output.CodeQueryError,
		"write rejected by server", "")
}

func (a apiV2) configPublish(ctx context.Context, dataID, group, namespace, content, contentType string) error {
	params := url.Values{
		"dataId":      {dataID},
		"group":       {group},
		"namespaceId": {ns2(namespace)},
		"content":     {content},
	}
	if contentType != "" {
		params.Set("type", contentType)
	}
	r, err := a.c.send(ctx, http.MethodPost, "/nacos/v2/cs/config", params, nil, nil)
	if err != nil && r != nil && r.status == http.StatusNotFound {
		params.Set("tenant", params.Get("namespaceId"))
		params.Del("namespaceId")
		r1, err1 := a.c.send(ctx, http.MethodPost, "/nacos/v1/cs/configs", params, nil, nil)
		if err1 != nil {
			return err1
		}
		return a.c.writeOK(r1.body)
	}
	if err != nil {
		return err
	}
	return a.c.writeOK(r.body)
}

func (a apiV2) configDelete(ctx context.Context, dataID, group, namespace string) error {
	r, err := a.c.send(ctx, http.MethodDelete, "/nacos/v2/cs/config", url.Values{
		"dataId":      {dataID},
		"group":       {group},
		"namespaceId": {ns2(namespace)},
	}, nil, nil)
	if err != nil && r != nil && r.status == http.StatusNotFound {
		r1, err1 := a.c.send(ctx, http.MethodDelete, "/nacos/v1/cs/configs", url.Values{
			"dataId": {dataID},
			"group":  {group},
			"tenant": {ns2(namespace)},
		}, nil, nil)
		if err1 != nil {
			return err1
		}
		return a.c.writeOK(r1.body)
	}
	if err != nil {
		return err
	}
	return a.c.writeOK(r.body)
}

func (a apiV2) configList(ctx context.Context, dataID, group, namespace string, pageNo, pageSize int) (*listPage, error) {
	// The accurate search is the only 2.x list flavor that reliably
	// populates the item type — older servers (verified on 2.2.0) answer
	// blur items with a null type. The dataId filter is therefore applied
	// client-side, with the same wildcard semantics the server's blur
	// search has.
	r, err := a.c.send(ctx, http.MethodGet, "/nacos/v1/cs/configs", url.Values{
		"search":   {"accurate"},
		"dataId":   {""},
		"group":    {group},
		"tenant":   {ns2(namespace)},
		"pageNo":   {strconv.Itoa(pageNo)},
		"pageSize": {strconv.Itoa(pageSize)},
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
	return parseConfigPage(m, blurPattern(dataID), group)
}

// configType looks up a config's server-recorded type via an exact
// (accurate) search. Best-effort: any failure yields "".
func (a apiV2) configType(ctx context.Context, dataID, group, namespace string) string {
	r, err := a.c.send(ctx, http.MethodGet, "/nacos/v1/cs/configs", url.Values{
		"search":   {"accurate"},
		"dataId":   {dataID},
		"group":    {group},
		"tenant":   {ns2(namespace)},
		"pageNo":   {"1"},
		"pageSize": {"1"},
	}, nil, nil)
	if err != nil {
		return ""
	}
	v, err := a.c.decodeData(r.body)
	if err != nil {
		return ""
	}
	m, ok := v.(map[string]any)
	if !ok {
		return ""
	}
	items, _ := pageItems(m, "pageItems", "items", "list")
	for _, raw := range items {
		it, _ := raw.(map[string]any)
		if strOf(it, "dataId") == dataID {
			return strOf(it, "type")
		}
	}
	return ""
}

// Compile once per page. Wildcards match Unicode characters, including slashes.
func compileWildcard(pattern string) (*regexp.Regexp, error) {
	escaped := regexp.QuoteMeta(pattern)
	escaped = strings.ReplaceAll(escaped, `\*`, ".*")
	escaped = strings.ReplaceAll(escaped, `\?`, ".")
	return regexp.Compile("(?s)^" + escaped + "$")
}

func (a apiV2) serviceList(ctx context.Context, namespace, group string, pageNo, pageSize int) (*listPage, error) {
	params := url.Values{
		"pageNo":      {strconv.Itoa(pageNo)},
		"pageSize":    {strconv.Itoa(pageSize)},
		"namespaceId": {ns2(namespace)},
	}
	if group != "" {
		params.Set("groupName", group)
	}
	r, err := a.c.send(ctx, http.MethodGet, "/nacos/v1/ns/service/list", params, nil, nil)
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

func (a apiV2) serviceDetail(ctx context.Context, service, group, namespace string) (any, error) {
	r, err := a.c.send(ctx, http.MethodGet, "/nacos/v1/ns/service", url.Values{
		"serviceName": {service},
		"namespaceId": {ns2(namespace)},
		"groupName":   {group},
	}, nil, nil)
	if err != nil {
		return nil, err
	}
	return a.c.decodeData(r.body)
}

func (a apiV2) instanceList(ctx context.Context, service, group, namespace string) ([]instanceInfo, error) {
	r, err := a.c.send(ctx, http.MethodGet, "/nacos/v1/ns/instance/list", url.Values{
		"serviceName": {service},
		"namespaceId": {ns2(namespace)},
		"groupName":   {group},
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
			"unexpected instance list response", "")
	}
	return parseHosts(m["hosts"])
}

func (a apiV2) namespaceList(ctx context.Context) ([]namespaceInfo, error) {
	r, err := a.c.send(ctx, http.MethodGet, "/nacos/v1/console/namespaces", nil, nil, nil)
	if err != nil {
		return nil, err
	}
	v, err := a.c.decodeData(r.body)
	if err != nil {
		return nil, err
	}
	return parseNamespaces(v)
}

// namespaceCreate creates a namespace: a blank customNamespaceId lets the
// server generate a UUID; the connector always passes an explicit id.
// The show name must satisfy the server's pattern (a failure comes back
// as a bare false).
func (a apiV2) namespaceCreate(ctx context.Context, id, name, desc string) error {
	r, err := a.c.send(ctx, http.MethodPost, "/nacos/v1/console/namespaces", url.Values{
		"customNamespaceId": {id},
		"namespaceName":     {name},
		"namespaceDesc":     {desc},
	}, nil, nil)
	if err != nil {
		return err
	}
	return a.c.writeOK(r.body)
}

// namespaceUpdate edits a namespace's show name/description. The 2.x
// public namespace is addressed by its real (empty) id.
func (a apiV2) namespaceUpdate(ctx context.Context, id, name, desc string) error {
	r, err := a.c.send(ctx, http.MethodPut, "/nacos/v1/console/namespaces", url.Values{
		"namespace":         {ns2(id)},
		"namespaceShowName": {name},
		"namespaceDesc":     {desc},
	}, nil, nil)
	if err != nil {
		return err
	}
	return a.c.writeOK(r.body)
}

func parseNamespaces(v any) ([]namespaceInfo, error) {
	items, ok := v.([]any)
	if !ok {
		return nil, output.NewError(output.CodeQueryError, "unexpected namespaces response", "")
	}
	var out []namespaceInfo
	for _, raw := range items {
		m, ok := raw.(map[string]any)
		if !ok {
			return nil, output.NewError(output.CodeQueryError, "malformed namespace entry", "")
		}
		out = append(out, namespaceInfo{
			Namespace:   ns2Display(strOf(m, "namespaceId", "namespace")),
			ShowName:    strOf(m, "namespaceShowName", "namespaceName", "showName"),
			Quota:       numericField(m["quota"]),
			ConfigCount: numericField(m["configCount"]),
		})
	}
	return out, nil
}

func parseHosts(v any) ([]instanceInfo, error) {
	items, ok := v.([]any)
	if !ok {
		return nil, output.NewError(output.CodeQueryError, "missing hosts array", "")
	}
	var out []instanceInfo
	for _, raw := range items {
		m, ok := raw.(map[string]any)
		if !ok {
			return nil, output.NewError(output.CodeQueryError, "malformed instance entry", "")
		}
		out = append(out, instanceInfo{
			IP: strOf(m, "ip"), Port: numericField(m["port"]), Healthy: m["healthy"], Enabled: m["enabled"], Weight: numericField(m["weight"]),
		})
	}
	return out, nil
}
