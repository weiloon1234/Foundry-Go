package http

import (
	"context"
	"path/filepath"
	"slices"
	"strings"

	"github.com/weiloon1234/Foundry-Go/contract"
	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/callback"
	"github.com/weiloon1234/Foundry-Go/internal/httpquery"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
)

// Multipart binds declared form parts to one concrete request DTO. Text parts
// reuse typed URL scalar codecs; JSON parts reuse explicit JSON contracts.
// File parts retain request-owned UploadedFile handles. No model becomes a DTO.
// The zero descriptor is invalid. Generated forms use these same declarations.
type Multipart[B any] struct {
	parts     []MultipartPart[B]
	indexes   map[string]int
	text      Query[B]
	directory string
	pool      *UploadPool
	err       error
}

// DefineMultipart snapshots exact case-sensitive wire names. Repeated parts
// use the same literal name; brackets and dots do not imply nested objects.
func DefineMultipart[B any](parts ...MultipartPart[B]) Multipart[B] {
	d := Multipart[B]{parts: slices.Clone(parts), indexes: make(map[string]int, len(parts))}
	slices.SortFunc(d.parts, func(a, b MultipartPart[B]) int { return strings.Compare(a.info.Name, b.info.Name) })
	var text []QueryParameter[B]
	for i, part := range d.parts {
		if part.err != nil {
			d.err = part.err
			break
		}
		_, duplicate := d.indexes[part.info.Name]
		if !httpquery.ValidName(part.info.Name) || duplicate || part.kind == "" || part.kind != MultipartText && part.assign == nil {
			d.err = safeerror.NewFault(fault.Invalid, "multipart part requires a unique name, type and field selector")
			break
		}
		if part.kind == MultipartText {
			text = append(text, part.text)
		}
		d.indexes[part.info.Name] = i
	}
	d.text = DefineQuery(text...)
	return d
}

// MultipartDirectory configures a server-owned absolute directory. Empty uses
// the operating system's temporary directory. Assembly performs no file I/O;
// each request lazily creates a private directory inside this configured root.
func MultipartDirectory[B any](d Multipart[B], directory string) Multipart[B] {
	d.directory = directory
	return d
}

// ValidateMultipart checks retained descriptor errors, upload indexes, the server
// temporary directory and text-field declaration.
func ValidateMultipart[B any](d Multipart[B]) error {
	if d.err != nil {
		return d.err
	}
	if d.indexes == nil {
		return safeerror.NewFault(fault.Invalid, "multipart descriptor is not defined")
	}
	if strings.IndexByte(d.directory, 0) >= 0 || d.directory != "" && !filepath.IsAbs(d.directory) {
		return safeerror.NewFault(fault.Invalid, "upload temporary directory must be an absolute server path")
	}
	if d.pool != nil && d.directory != d.pool.pool.Directory() {
		return safeerror.NewFault(fault.Invalid, "multipart directory differs from its admission pool")
	}
	return validateBodyQuery(d.text)
}

// InspectMultipart returns owned metadata from the codecs used for actual decoding.
// Files are explicit multipart values and do not acquire a JSON model schema.
func InspectMultipart[B any](d Multipart[B]) (MultipartInfo, error) {
	if err := ValidateMultipart(d); err != nil {
		return MultipartInfo{}, err
	}
	info := MultipartInfo{Parts: make([]MultipartPartInfo, len(d.parts))}
	text, err := QueryParameters(d.text)
	if err != nil {
		return MultipartInfo{}, err
	}
	textIndex := 0
	for i, part := range d.parts {
		info.Parts[i] = MultipartPartInfo{QueryParameterInfo: part.info, Kind: part.kind}
		if part.kind == MultipartText {
			info.Parts[i].QueryParameterInfo = text[textIndex]
			textIndex++
		}
		if part.schema != nil {
			schema, err := part.schema()
			if err != nil {
				return MultipartInfo{}, err
			}
			info.Parts[i].Schema = &schema
		}
	}
	return info, nil
}

// MultipartKind identifies each declared part's transport representation.
type MultipartKind string

const (
	// MultipartText is a text field decoded by a URL scalar codec, declared with TextPart.
	MultipartText MultipartKind = "text"
	// MultipartFile is an uploaded file: a part with a filename, captured to a temporary file.
	MultipartFile MultipartKind = "file"
	// MultipartJSON is an application/json part decoded by its declared JSON contract.
	MultipartJSON MultipartKind = "json"
)

// MultipartPartInfo shares scalar/cardinality metadata with query bindings.
// Scalar and DefaultURL apply only to text parts; JSON parts supply Schema.
// A file has neither a scalar codec nor a JSON schema.
type MultipartPartInfo struct {
	// QueryParameterInfo holds the part's wire name and cardinality and, for a text part, its scalar codec.
	QueryParameterInfo
	// Kind says whether the part is sent as text, a file or JSON.
	Kind MultipartKind `json:"kind"`
	// Schema describes a JSON part; nil for text and file parts.
	Schema *contract.Schema `json:"schema,omitempty"`
}

// MultipartInfo describes the declared parts of a multipart request.
type MultipartInfo struct {
	// Parts lists the declared parts, sorted by wire name.
	Parts []MultipartPartInfo `json:"parts"`
}

// MultipartError reports bounded field diagnostics without submitted names,
// filenames, values or reader errors in its public text. Paths are JSON Pointers
// over declared form names, including repeated-part indexes where applicable.
type MultipartError struct {
	issues []contract.Issue
	cause  error
}

// Error returns a generic multipart failure message without exposing input.
func (*MultipartError) Error() string { return "invalid multipart form" }

// GoString returns the generic multipart failure message.
func (e *MultipartError) GoString() string { return e.Error() }

// Is reports whether target is fault.Invalid.
func (*MultipartError) Is(target error) bool { return target == fault.Invalid }

// Unwrap returns the underlying cause.
func (e *MultipartError) Unwrap() error { return e.cause }

// Issues returns a copy of the multipart validation issues.
func (e *MultipartError) Issues() []contract.Issue { return slices.Clone(e.issues) }

func multipartFailure(issues []contract.Issue, cause error) error {
	failure := &MultipartError{issues: issues, cause: cause}
	return safeerror.Owned(failure.Error(), failure)
}

func multipartIssue(path string, code contract.IssueCode) error {
	return multipartFailure([]contract.Issue{{Path: path, Code: code}}, nil)
}

func multipartBind[B any](d Multipart[B], ctx context.Context, input multipartInput, limits EndpointLimits) (B, error) {
	var issues []contract.Issue
	for i, part := range d.parts {
		if code := parameterCardinalityIssue(part.info, input.counts[i]); code != "" && len(issues) < limits.Multipart.Issues {
			issues = append(issues, contract.Issue{Path: queryIssuePath(part.info.Name), Code: code})
		}
	}
	if len(issues) != 0 {
		return *new(B), multipartFailure(issues, nil)
	}
	result, err := queryDecodeValues(d.text, ctx, input.text, limits.Multipart.Issues)
	if err != nil {
		if failure, ok := safeerror.UnwrapOwned(err).(*QueryError); ok {
			return *new(B), multipartFailure(failure.Issues(), err)
		}
		return *new(B), err
	}
	var returned error
	jsonLimits := limits.Body
	jsonLimits.Issues = min(jsonLimits.Issues, limits.Multipart.Issues)
	owned := callback.Isolated("decode multipart fields", func() error {
		for _, part := range d.parts {
			if ctx.Err() != nil {
				break
			}
			if part.assign != nil {
				returned = part.assign(ctx, &result, input.values[part.info.Name], jsonLimits)
				if returned != nil {
					break
				}
			}
		}
		return nil
	})
	if owned != nil {
		return *new(B), safeerror.WrapFailure(fault.Internal, "multipart field callback failed", owned)
	}
	if err := ctx.Err(); err != nil {
		return *new(B), err
	}
	if returned != nil {
		return *new(B), returned
	}
	return result, nil
}
