package manifest_test

import (
	"context"
	"slices"
	"testing"

	"github.com/weiloon1234/Foundry-Go/contract"
	"github.com/weiloon1234/Foundry-Go/contract/manifest"
	foundryhttp "github.com/weiloon1234/Foundry-Go/http"
	"github.com/weiloon1234/Foundry-Go/imaging"
	"github.com/weiloon1234/Foundry-Go/validation"
	imagingvalidation "github.com/weiloon1234/Foundry-Go/validation/imaging"
)

func TestFileKindRulesPublishBrowserExtensions(t *testing.T) {
	for _, tc := range []struct {
		name       string
		rule       validation.Rule[foundryhttp.UploadedFile]
		extensions []string
	}{
		{"documents", validation.FileKinds[foundryhttp.UploadedFile](validation.TextKind(), validation.ZIPContainerKind("docx")), []string{"docx", "txt"}},
		{"images", imagingvalidation.Kinds[foundryhttp.UploadedFile](imaging.DefaultLimits(), validation.DimensionConstraints{MaxWidth: 1000}, imagingvalidation.PNGKind(), imagingvalidation.AVIFKind()), []string{"avif", "png"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			type form struct{ File foundryhttp.UploadedFile }
			field := validation.DefineField("file", func(f form) foundryhttp.UploadedFile { return f.File })
			rules := validation.Rules(field, validation.Bail(validation.FileMaxSize[foundryhttp.UploadedFile](1024), validation.WithMessage(tc.rule, "Choose an accepted file.")))
			body := foundryhttp.MultipartDirectory(foundryhttp.DefineMultipart(foundryhttp.FilePart("file", func(f *form) *foundryhttp.UploadedFile { return &f.File })), t.TempDir())
			route := foundryhttp.DefineRoute(foundryhttp.RouteSpec{ID: "file.upload", Method: foundryhttp.POST, Access: foundryhttp.Public}, foundryhttp.StaticPath("/file"))
			endpoint := foundryhttp.ValidateBody(foundryhttp.DefineEndpoint(route, foundryhttp.EmptyQuery(), foundryhttp.MultipartBody(body), foundryhttp.JSONResponse(201, contract.StringJSON[string]())), rules)
			router, err := foundryhttp.NewRouter(endpoint.Handle(func(context.Context, foundryhttp.Input[foundryhttp.NoPath, foundryhttp.NoQuery, form]) (string, error) {
				return "", nil
			}))
			if err != nil {
				t.Fatal(err)
			}
			source, err := manifest.Build(t.Context(), manifest.Sources{HTTP: router})
			if err != nil {
				t.Fatal(err)
			}
			doc, err := source.Snapshot()
			if err != nil {
				t.Fatal(err)
			}
			part := doc.HTTP[0].Body.Parts[0]
			if !slices.Equal(part.Extensions, tc.extensions) || part.MaxBytes != 1024 {
				t.Fatal("kind metadata lost in manifest", part)
			}
			encoded, err := source.JSON()
			if err != nil {
				t.Fatal(err)
			}
			if _, err := manifest.Decode(encoded); err != nil {
				t.Fatal(err)
			}
		})
	}
}

// A part named like the request location that holds it gets its own rules only.
func TestFilePartNamedBodyKeepsItsOwnLimits(t *testing.T) {
	type form struct{ Body, Thumbnail foundryhttp.UploadedFile }
	large := validation.DefineField("body", func(f form) foundryhttp.UploadedFile { return f.Body })
	small := validation.DefineField("thumbnail", func(f form) foundryhttp.UploadedFile { return f.Thumbnail })
	body := foundryhttp.MultipartDirectory(foundryhttp.DefineMultipart(
		foundryhttp.FilePart("body", func(f *form) *foundryhttp.UploadedFile { return &f.Body }),
		foundryhttp.FilePart("thumbnail", func(f *form) *foundryhttp.UploadedFile { return &f.Thumbnail })), t.TempDir())
	route := foundryhttp.DefineRoute(foundryhttp.RouteSpec{ID: "file.upload", Method: foundryhttp.POST, Access: foundryhttp.Public}, foundryhttp.StaticPath("/file"))
	endpoint := foundryhttp.ValidateBody(foundryhttp.DefineEndpoint(route, foundryhttp.EmptyQuery(), foundryhttp.MultipartBody(body), foundryhttp.JSONResponse(201, contract.StringJSON[string]())),
		validation.Rules(large, validation.FileMaxSize[foundryhttp.UploadedFile](4096)),
		validation.Rules(small, validation.FileMaxSize[foundryhttp.UploadedFile](512), validation.FileExtensions[foundryhttp.UploadedFile]("png")))
	router, err := foundryhttp.NewRouter(endpoint.Handle(func(context.Context, foundryhttp.Input[foundryhttp.NoPath, foundryhttp.NoQuery, form]) (string, error) {
		return "", nil
	}))
	if err != nil {
		t.Fatal(err)
	}
	source, err := manifest.Build(t.Context(), manifest.Sources{HTTP: router})
	if err != nil {
		t.Fatal(err)
	}
	doc, err := source.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	for _, part := range doc.HTTP[0].Body.Parts {
		if part.Name == "body" && (part.MaxBytes != 4096 || len(part.Extensions) != 0) || part.Name == "thumbnail" && (part.MaxBytes != 512 || !slices.Equal(part.Extensions, []string{"png"})) {
			t.Error("a part published another part's limits", part)
		}
	}
}

// Guide docs/guides/client-forms.md: conditional rules (`When`, `Unless`)
// publish nothing for the browser. A size limit that applies only when a
// condition holds must not become the part's unconditional maxBytes.
func TestConditionalFileMaxSizeIsNotPublishedAsTheControlLimit(t *testing.T) {
	type form struct{ File foundryhttp.UploadedFile }
	field := validation.DefineField("file", func(f form) foundryhttp.UploadedFile { return f.File })
	// The condition rejects every 1500 byte file, so the size rule is skipped for it.
	condition := validation.FileMaxSize[foundryhttp.UploadedFile](10)
	for name, rule := range map[string]validation.Rule[foundryhttp.UploadedFile]{
		"when":   validation.When(validation.FileMaxSize[foundryhttp.UploadedFile](100_000), validation.FileMaxSize[foundryhttp.UploadedFile](1024)),
		"unless": validation.Unless(condition, validation.FileMaxSize[foundryhttp.UploadedFile](1024)),
	} {
		t.Run(name, func(t *testing.T) {
			rules := validation.Rules(field, rule)
			body := foundryhttp.MultipartDirectory(foundryhttp.DefineMultipart(foundryhttp.FilePart("file", func(f *form) *foundryhttp.UploadedFile { return &f.File })), t.TempDir())
			route := foundryhttp.DefineRoute(foundryhttp.RouteSpec{ID: "file.upload", Method: foundryhttp.POST, Access: foundryhttp.Public}, foundryhttp.StaticPath("/file"))
			endpoint := foundryhttp.ValidateBody(foundryhttp.DefineEndpoint(route, foundryhttp.EmptyQuery(), foundryhttp.MultipartBody(body), foundryhttp.JSONResponse(201, contract.StringJSON[string]())), rules)
			router, err := foundryhttp.NewRouter(endpoint.Handle(func(context.Context, foundryhttp.Input[foundryhttp.NoPath, foundryhttp.NoQuery, form]) (string, error) {
				return "", nil
			}))
			if err != nil {
				t.Fatal(err)
			}
			source, err := manifest.Build(t.Context(), manifest.Sources{HTTP: router})
			if err != nil {
				t.Fatal(err)
			}
			doc, err := source.Snapshot()
			if err != nil {
				t.Fatal(err)
			}
			part := doc.HTTP[0].Body.Parts[0]
			if want := foundryhttp.DefaultMultipartLimits().FileBytes; part.MaxBytes != want {
				t.Fatalf("a conditional size limit became the unconditional control limit: maxBytes = %d, transport cap = %d", part.MaxBytes, want)
			}
		})
	}
}
