package nacos

import (
	"strconv"
	"strings"

	"github.com/ravenmk2/muxcat/internal/jsonutil"
	"github.com/ravenmk2/muxcat/internal/output"
)

// Scanned counts server items before local filtering on 2.x.
type listPage struct {
	Total   int64
	Scanned int
	Rows    [][]any
}

func collectPages(limit int, fetch func(page, size int) (*listPage, error)) ([][]any, bool, error) {
	size := 500
	if limit > 0 && limit < size {
		size = limit + 1
	}
	var rows [][]any
	var scanned int64
	for number := 1; ; number++ {
		page, err := fetch(number, size)
		if err != nil {
			return rows, true, err
		}
		scanned += int64(page.Scanned)
		rows = append(rows, page.Rows...)
		if limit > 0 && len(rows) > limit {
			return rows[:limit], true, nil
		}
		if scanned > page.Total {
			return rows, true, output.NewError(output.CodeQueryError, "inconsistent Nacos page total", "retry the listing")
		}
		if scanned == page.Total {
			return rows, false, nil
		}
		if page.Scanned == 0 {
			return rows, true, output.NewError(output.CodeQueryError, "empty Nacos page before the reported total", "retry the listing")
		}
	}
}

func pageTotal(m map[string]any) (int64, error) {
	for _, key := range []string{"totalCount", "count", "total"} {
		raw, present := m[key]
		if !present {
			continue
		}
		n, ok := jsonutil.Int64(raw)
		if s, asString := raw.(string); asString {
			v, err := strconv.ParseInt(s, 10, 64)
			n, ok = v, err == nil
		}
		if ok && n >= 0 {
			return n, nil
		}
		break
	}
	return 0, output.NewError(output.CodeQueryError, "missing or invalid Nacos page total", "")
}

func pageItems(m map[string]any, keys ...string) ([]any, error) {
	for _, key := range keys {
		if items, ok := m[key].([]any); ok {
			return items, nil
		}
	}
	return nil, output.NewError(output.CodeQueryError, "missing Nacos list items", "")
}

func parseConfigPage(m map[string]any, pattern, group string) (*listPage, error) {
	items, err := pageItems(m, "pageItems", "items", "list")
	if err != nil {
		return nil, err
	}
	total, err := pageTotal(m)
	if err != nil {
		return nil, err
	}
	page := &listPage{Total: total, Scanned: len(items)}
	match, err := compileWildcard(pattern)
	if err != nil {
		return nil, output.NewError(output.CodeConfigInvalid, "invalid data ID filter", "check the filter text and length")
	}
	for _, raw := range items {
		item, _ := raw.(map[string]any)
		id := strOf(item, "dataId")
		if id == "" {
			return nil, output.NewError(output.CodeQueryError, "missing config dataId", "")
		}
		g := strOf(item, "groupName", "group")
		if group != "" && g != group || pattern != "" && !match.MatchString(id) {
			continue
		}
		page.Rows = append(page.Rows, []any{id, g, strOf(item, "type", "contentType")})
	}
	return page, nil
}

func parseServicePage(m map[string]any, filter string) (*listPage, error) {
	items, err := pageItems(m, "serviceList", "doms", "pageItems", "items", "list")
	if err != nil {
		return nil, err
	}
	total, err := pageTotal(m)
	if err != nil {
		return nil, err
	}
	page := &listPage{Total: total, Scanned: len(items)}
	for _, raw := range items {
		name, _ := raw.(string)
		group := ""
		if item, ok := raw.(map[string]any); ok {
			name = strOf(item, "name", "serviceName")
			group = strOf(item, "groupName", "group")
		}
		if g, n, ok := strings.Cut(name, "@@"); ok && (group == "" || group == g) {
			group, name = g, n
		}
		if group == "" {
			group = filter
		}
		if filter != "" && group != filter {
			continue
		}
		if name == "" {
			return nil, output.NewError(output.CodeQueryError, "missing service name", "")
		}
		page.Rows = append(page.Rows, []any{name, group})
	}
	return page, nil
}
