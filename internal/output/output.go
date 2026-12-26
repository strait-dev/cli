package output

import (
	"bytes"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"reflect"
	"sort"
	"strings"
	"text/tabwriter"
	"text/template"

	"github.com/PaesslerAG/jsonpath"
	"github.com/samber/lo"
	"gopkg.in/yaml.v3"
)

// The formats Render knows. formatJSON is also the one used when no format is named and stdout is not a
// terminal; formatCompact is JSON on one line, without zero values.
const (
	formatTable    = "table"
	formatWide     = "wide"
	formatJSON     = "json"
	formatYAML     = "yaml"
	formatCSV      = "csv"
	formatJSONL    = "jsonl"
	formatCompact  = "compact"
	formatTemplate = "go-template"
	formatJSONPath = "jsonpath"
)

// Formats are the names Render knows.
var Formats = []string{formatTable, formatWide, formatJSON, formatYAML, formatCSV, formatJSONL, formatCompact, formatTemplate, formatJSONPath}

// OptionError is a format, a template or a JSONPath that cannot be used: the caller's input, not a failure.
type OptionError struct {
	Message string
}

func (e *OptionError) Error() string { return e.Message }

// CheckOptions refuses a format Render does not know, and a go-template or jsonpath format without its
// expression, before any work is done.
func CheckOptions(opts Options) error {
	format := strings.TrimSpace(opts.Format)
	switch {
	case format == "":
		return nil
	case !lo.Contains(Formats, format):
		return &OptionError{Message: fmt.Sprintf("unknown output format %q: use one of %s", format, strings.Join(Formats, ", "))}
	case format == formatTemplate && strings.TrimSpace(opts.Template) == "":
		return &OptionError{Message: "--format go-template needs --output-template"}
	case format == formatJSONPath && strings.TrimSpace(opts.JSONPath) == "":
		return &OptionError{Message: "--format jsonpath needs --output-jsonpath"}
	}
	return nil
}

// Generic is data as JSON sees it: structs become maps keyed by their json names, and numbers stay exact
// (an integer is an int64). Formats other than JSON render this form, so every format has the same keys.
func Generic(data any) (any, error) {
	raw, err := json.Marshal(data)
	if err != nil {
		return nil, fmt.Errorf("encode the data: %w", err)
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, fmt.Errorf("decode the data: %w", err)
	}
	return exactNumbers(v), nil
}

// exactNumbers turns each json.Number into an int64 when it is one, else a float64.
func exactNumbers(v any) any {
	switch val := v.(type) {
	case map[string]any:
		for k, child := range val {
			val[k] = exactNumbers(child)
		}
		return val
	case []any:
		for i, child := range val {
			val[i] = exactNumbers(child)
		}
		return val
	case json.Number:
		if n, err := val.Int64(); err == nil {
			return n
		}
		if f, err := val.Float64(); err == nil {
			return f
		}
		return val.String()
	}
	return v
}

// Options choose the format of Render and what it shows.
type Options struct {
	Format    string
	NoHeaders bool
	Template  string
	JSONPath  string
	TTY       bool
	// Columns, when set, restricts and orders the columns shown in table/wide
	// output. Unknown columns render as empty cells; other formats are
	// unaffected. Empty means "show every field" (the default behaviour).
	Columns []string
	// Reveal turns the redaction off. Without it, anything that looks like a
	// Strait key or secret is replaced in every format.
	Reveal bool
	// Secrets are exact values to redact besides the known shapes, such as the key in use.
	Secrets []string
}

// Render writes data in the format of opts. Keys and secrets are redacted from
// the output in every format unless opts.Reveal is set.
func Render(w io.Writer, data any, opts Options) error {
	if opts.Reveal {
		return render(w, data, opts)
	}
	var buf bytes.Buffer
	if err := render(&buf, data, opts); err != nil {
		return err
	}
	_, err := w.Write(RedactBytes(buf.Bytes(), opts.Secrets...))
	return err
}

func render(w io.Writer, data any, opts Options) error {
	format := strings.TrimSpace(opts.Format)
	if format == "" {
		format = defaultFormat(opts.TTY)
	}

	switch format {
	case formatTable, formatWide:
		return renderTable(w, data, opts.NoHeaders, opts.Columns)
	case formatJSON:
		return renderJSON(w, data)
	case formatYAML:
		return renderYAML(w, data)
	case formatCSV:
		return renderCSV(w, data)
	case formatJSONL:
		return renderJSONL(w, data)
	case formatCompact:
		return renderCompact(w, data)
	case formatTemplate:
		return renderTemplate(w, data, opts.Template)
	case formatJSONPath:
		return renderJSONPath(w, data, opts.JSONPath)
	default:
		return &OptionError{Message: fmt.Sprintf("unknown output format %q: use one of %s", format, strings.Join(Formats, ", "))}
	}
}

// defaultFormat is the format when none is named: a table for people, JSON for programs.
func defaultFormat(tty bool) string {
	if tty {
		return formatTable
	}
	return formatJSON
}

func renderJSON(w io.Writer, data any) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(data)
}

func renderYAML(w io.Writer, data any) error {
	generic, err := Generic(data)
	if err != nil {
		return err
	}
	enc, err := yaml.Marshal(generic)
	if err != nil {
		return err
	}
	_, err = w.Write(enc)
	return err
}

// renderJSONL emits one compact JSON object per line (newline-delimited JSON).
// Slices are unwrapped so each element becomes its own line.
// Single objects are emitted as a single line.
func renderJSONL(w io.Writer, data any) error {
	enc := json.NewEncoder(w)
	v := reflect.ValueOf(data)
	for v.Kind() == reflect.Pointer {
		if v.IsNil() {
			return nil
		}
		v = v.Elem()
	}
	if v.Kind() == reflect.Slice {
		for i := range v.Len() {
			if err := enc.Encode(v.Index(i).Interface()); err != nil {
				return err
			}
		}
		return nil
	}
	return enc.Encode(data)
}

// renderCompact emits compact single-line JSON with zero/empty fields stripped.
// Useful for agent consumers where token efficiency matters.
func renderCompact(w io.Writer, data any) error {
	raw, err := json.Marshal(data)
	if err != nil {
		return err
	}
	var generic any
	if err := json.Unmarshal(raw, &generic); err != nil {
		return err
	}
	stripped := stripZeroValues(generic)
	enc := json.NewEncoder(w)
	return enc.Encode(stripped)
}

// stripZeroValues recursively removes keys whose values are nil, "", 0, false,
// empty slice, or empty map from JSON-decoded data structures.
func stripZeroValues(v any) any {
	switch val := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(val))
		for k, child := range val {
			if isZero(child) {
				continue
			}
			out[k] = stripZeroValues(child)
		}
		return out
	case []any:
		out := make([]any, 0, len(val))
		for _, item := range val {
			out = append(out, stripZeroValues(item))
		}
		return out
	default:
		return v
	}
}

// isZero reports whether a JSON-decoded value should be considered zero/empty.
func isZero(v any) bool {
	if v == nil {
		return true
	}
	switch val := v.(type) {
	case string:
		return val == ""
	case float64:
		return val == 0
	case bool:
		return !val
	case []any:
		return len(val) == 0
	case map[string]any:
		return len(val) == 0
	}
	return false
}

func renderTable(w io.Writer, data any, noHeaders bool, columns []string) error {
	headers, rows, err := rowsFromData(data)
	if err != nil {
		return err
	}
	// An explicit column set overrides the discovered headers: it restricts and
	// orders the visible columns. Missing keys fall through to empty cells.
	if len(columns) > 0 {
		headers = columns
	}

	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	if !noHeaders {
		_, _ = fmt.Fprintln(tw, strings.Join(headers, "\t"))
	}
	for _, row := range rows {
		cells := lo.Map(headers, func(h string, _ int) string { return row[h] })
		_, _ = fmt.Fprintln(tw, strings.Join(cells, "\t"))
	}

	return tw.Flush()
}

func renderCSV(w io.Writer, data any) error {
	headers, rows, err := rowsFromData(data)
	if err != nil {
		return err
	}

	cw := csv.NewWriter(w)
	if err := cw.Write(headers); err != nil {
		return err
	}
	for _, row := range rows {
		record := lo.Map(headers, func(h string, _ int) string { return row[h] })
		if err := cw.Write(record); err != nil {
			return err
		}
	}
	cw.Flush()
	return cw.Error()
}

func renderTemplate(w io.Writer, data any, tpl string) error {
	if strings.TrimSpace(tpl) == "" {
		return &OptionError{Message: "--format go-template needs --output-template"}
	}
	t, err := template.New("out").Parse(tpl)
	if err != nil {
		return &OptionError{Message: "--output-template: " + err.Error()}
	}
	return t.Execute(w, data)
}

func renderJSONPath(w io.Writer, data any, expr string) error {
	if strings.TrimSpace(expr) == "" {
		return &OptionError{Message: "--format jsonpath needs --output-jsonpath"}
	}
	raw, err := json.Marshal(data)
	if err != nil {
		return err
	}

	var in any
	if err := json.Unmarshal(raw, &in); err != nil {
		return err
	}

	out, err := jsonpath.Get(expr, in)
	if err != nil {
		return &OptionError{Message: "--output-jsonpath " + expr + ": " + err.Error()}
	}

	switch v := out.(type) {
	case string:
		_, err = io.WriteString(w, v)
		return err
	default:
		enc := json.NewEncoder(w)
		return enc.Encode(v)
	}
}

func rowsFromData(data any) (columns []string, rows []map[string]string, err error) {
	v := reflect.ValueOf(data)
	if !v.IsValid() {
		return nil, nil, errors.New("invalid data")
	}

	for v.Kind() == reflect.Pointer {
		if v.IsNil() {
			return nil, nil, errors.New("nil data")
		}
		v = v.Elem()
	}

	if v.Kind() == reflect.Slice {
		return rowsFromSlice(v)
	}

	row, err := toStringMap(v)
	if err != nil {
		return nil, nil, err
	}
	headers := mapKeys(mapFromStringMap(row))
	return headers, []map[string]string{normalizeRow(row, headers)}, nil
}

// rowsFromSlice turns each element of a slice into a row. The headers are the union of the keys.
func rowsFromSlice(v reflect.Value) (columns []string, cells []map[string]string, err error) {
	if v.Len() == 0 {
		return []string{}, []map[string]string{}, nil
	}
	headers := map[string]struct{}{}
	rows := make([]map[string]string, 0, v.Len())
	for i := range v.Len() {
		row, err := toStringMap(v.Index(i))
		if err != nil {
			return nil, nil, err
		}
		for k := range row {
			headers[k] = struct{}{}
		}
		rows = append(rows, row)
	}
	headerList := mapKeys(headers)
	normalized := lo.Map(rows, func(r map[string]string, _ int) map[string]string {
		return normalizeRow(r, headerList)
	})
	return headerList, normalized, nil
}

func toStringMap(v reflect.Value) (map[string]string, error) {
	// Unwrap pointers and interfaces. Interface unwrapping matters for []any
	// rows (e.g. JSON decoded into a generic value), whose elements are
	// interface-kind values wrapping the underlying map/struct.
	for v.Kind() == reflect.Pointer || v.Kind() == reflect.Interface {
		if v.IsNil() {
			return nil, errors.New("nil row")
		}
		v = v.Elem()
	}

	switch v.Kind() {
	case reflect.Map:
		out := map[string]string{}
		iter := v.MapRange()
		for iter.Next() {
			k := fmt.Sprint(iter.Key().Interface())
			out[k] = stringify(iter.Value().Interface())
		}
		return out, nil
	case reflect.Struct:
		return structToStringMap(v), nil
	default:
		return nil, fmt.Errorf("unsupported data type %s", v.Kind())
	}
}

// structToStringMap maps the exported fields of a struct by their json name, or the lower-cased field name.
func structToStringMap(v reflect.Value) map[string]string {
	out := map[string]string{}
	t := v.Type()
	for i := range v.NumField() {
		field := t.Field(i)
		if !field.IsExported() {
			continue
		}
		name := field.Tag.Get("json")
		if name == "" {
			name = strings.ToLower(field.Name)
		} else {
			name, _, _ = strings.Cut(name, ",")
		}
		if name == "" || name == "-" {
			continue
		}
		out[name] = stringify(v.Field(i).Interface())
	}
	return out
}

func stringify(v any) string {
	if isNilPointer(v) {
		// A nil pointer is an absent value: an empty cell, never a call of String on nil.
		return ""
	}
	switch val := v.(type) {
	case string:
		return val
	case fmt.Stringer:
		return val.String()
	default:
		b, err := json.Marshal(val)
		if err != nil {
			return fmt.Sprint(val)
		}
		if len(b) == 0 {
			return ""
		}
		if b[0] == '"' {
			var s string
			if unmarshalErr := json.Unmarshal(b, &s); unmarshalErr == nil {
				return s
			}
		}
		return string(b)
	}
}

// isNilPointer reports whether v is a nil pointer of any type, which a type switch
// on fmt.Stringer would still match.
func isNilPointer(v any) bool {
	if v == nil {
		return false
	}
	rv := reflect.ValueOf(v)
	return rv.Kind() == reflect.Pointer && rv.IsNil()
}

func mapKeys(m map[string]struct{}) []string {
	keys := lo.Keys(m)
	sort.Strings(keys)
	return keys
}

func normalizeRow(in map[string]string, headers []string) map[string]string {
	out := make(map[string]string, len(headers))
	for _, h := range headers {
		out[h] = in[h]
	}
	return out
}

func mapFromStringMap(in map[string]string) map[string]struct{} {
	out := map[string]struct{}{}
	for k := range in {
		out[k] = struct{}{}
	}
	return out
}

func RenderToString(data any, opts Options) (string, error) {
	var buf bytes.Buffer
	if err := Render(&buf, data, opts); err != nil {
		return "", err
	}
	return buf.String(), nil
}
