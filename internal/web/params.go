package web

import (
	"iter"
	"maps"
	"net/url"
	"slices"
	"strings"

	"github.com/allister/allister/internal/library"
	"github.com/allister/allister/internal/plugin"
)

// paramReader reads the filter parameters of a request. A malformed or
// unknown parameter is refused by its key and otherwise ignored, so the page
// still shows and can name what it left out.
type paramReader struct {
	params   map[string][]string // see filterParams
	known    map[string]bool     // the keys asked for
	rejected map[string]bool
}

func newParamReader(q url.Values) *paramReader {
	return &paramReader{params: filterParams(q), known: map[string]bool{}, rejected: map[string]bool{}}
}

func (r *paramReader) reject(key string) { r.rejected[key] = true }

// all returns every value of the parameter.
func (r *paramReader) all(key string) []string {
	r.known[key] = true
	return r.params[key]
}

// one returns the parameter's value and whether there is one; a repeated
// parameter is refused and answers its first value.
func (r *paramReader) one(key string) (string, bool) {
	vals := r.all(key)
	if len(vals) == 0 {
		return "", false
	}
	if len(vals) > 1 {
		r.reject(key)
	}
	return vals[0], true
}

// flag reads a switch: "1" is on, no value is off, anything else is refused.
func (r *paramReader) flag(key string) bool {
	vals := r.all(key)
	if len(vals) == 1 && vals[0] == "1" {
		return true
	}
	if len(vals) > 0 {
		r.reject(key)
	}
	return false
}

// terms reads a repeatable genre or tag filter and its any/all mode
// (<key>_mode). The filter is refused where supported is false.
func (r *paramReader) terms(key string, supported bool) (vals []string, all bool) {
	switch mode := r.all(key + "_mode"); {
	case len(mode) == 0, len(mode) == 1 && mode[0] == "any":
	case len(mode) == 1 && mode[0] == "all":
		all = true
	default:
		r.reject(key + "_mode")
	}
	vals = r.all(key)
	if len(vals) == 0 {
		return nil, false
	}
	if !supported {
		r.reject(key)
		return nil, false
	}
	return r.distinct(key, vals), all
}

// distinct are the distinct values (case-insensitive) of the parameter key,
// at most maxTermValues: the scan stops at the first value beyond the cap
// (refusing the key), so the work stays bounded.
func (r *paramReader) distinct(key string, vals []string) []string {
	var keep []string
	for _, v := range vals {
		if slices.ContainsFunc(keep, func(x string) bool { return strings.EqualFold(x, v) }) {
			continue
		}
		if len(keep) == maxTermValues {
			r.reject(key)
			break
		}
		keep = append(keep, v)
	}
	return keep
}

// fields reads the f.<key> filters of the kind's filterable fields.
func (r *paramReader) fields(k plugin.KindDef) []fieldFilter {
	var out []fieldFilter
	for _, fd := range k.Fields {
		if !fd.Filterable {
			continue
		}
		key := "f." + fd.Key
		vals := r.all(key)
		if fd.Type == plugin.FieldNumber || fd.Type == plugin.FieldDate {
			vals = r.rangeValue(key, vals)
		}
		if len(vals) == 0 {
			continue
		}
		if len(vals) > 1 && fd.Type != plugin.FieldEnum && fd.Type != plugin.FieldList {
			r.reject(key)
			continue
		}
		if library.CheckFilter(k, library.Filter{Key: fd.Key, Op: filterOp(fd, vals), Values: vals}) != nil {
			r.reject(key)
			continue
		}
		out = append(out, fieldFilter{Key: fd.Key, Values: vals})
	}
	return out
}

// rangeValue is the value of a number or date filter: vals, the canonical
// "a..b" under key, else the one built from the form's two inputs
// (<key>.from and <key>.to). The canonical value wins: aliases beside it are
// refused.
func (r *paramReader) rangeValue(key string, vals []string) []string {
	from, to := r.all(key+".from"), r.all(key+".to")
	switch {
	case len(vals) > 0:
		if len(from) > 0 {
			r.reject(key + ".from")
		}
		if len(to) > 0 {
			r.reject(key + ".to")
		}
		return vals
	case len(from) == 0 && len(to) == 0:
		return nil
	case len(from) > 1 || len(to) > 1:
		r.reject(key)
		return nil
	}
	return []string{strings.Join(from, "") + ".." + strings.Join(to, "")}
}

// rejectUnknown refuses every key nothing asked for.
func (r *paramReader) rejectUnknown(keys iter.Seq[string]) {
	for key := range keys {
		if !r.known[key] {
			r.reject(key)
		}
	}
}

// rejectedKeys are the refused keys in order.
func (r *paramReader) rejectedKeys() []string {
	return slices.Sorted(maps.Keys(r.rejected))
}
