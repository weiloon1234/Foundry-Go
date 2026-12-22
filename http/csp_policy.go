package http

import (
	"net/url"
	"strings"

	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
)

// CSPPolicy describes one policy. Nil source slices omit a directive; an
// explicitly empty source slice emits 'none'. Sandbox has the same presence
// rule, with an empty slice enabling the full sandbox. A wholly empty policy
// is rejected. Browser enforcement and reporting remain browser responsibilities.
type CSPPolicy struct {
	// DefaultSrc lists the sources of the default-src directive; nil omits the directive and an empty slice emits 'none'.
	DefaultSrc []CSPSource
	// ScriptSrc lists the sources of the script-src directive; nil omits the directive and an empty slice emits 'none'.
	ScriptSrc []CSPSource
	// ScriptSrcElem lists the sources of the script-src-elem directive; nil omits the directive and an empty slice emits 'none'.
	ScriptSrcElem []CSPSource
	// ScriptSrcAttr lists the sources of the script-src-attr directive; nil omits the directive and an empty slice emits 'none'.
	ScriptSrcAttr []CSPSource
	// StyleSrc lists the sources of the style-src directive; nil omits the directive and an empty slice emits 'none'.
	StyleSrc []CSPSource
	// StyleSrcElem lists the sources of the style-src-elem directive; nil omits the directive and an empty slice emits 'none'.
	StyleSrcElem []CSPSource
	// StyleSrcAttr lists the sources of the style-src-attr directive; nil omits the directive and an empty slice emits 'none'.
	StyleSrcAttr []CSPSource
	// ChildSrc lists the sources of the child-src directive; nil omits the directive and an empty slice emits 'none'.
	ChildSrc []CSPSource
	// ConnectSrc lists the sources of the connect-src directive; nil omits the directive and an empty slice emits 'none'.
	ConnectSrc []CSPSource
	// FontSrc lists the sources of the font-src directive; nil omits the directive and an empty slice emits 'none'.
	FontSrc []CSPSource
	// FrameSrc lists the sources of the frame-src directive; nil omits the directive and an empty slice emits 'none'.
	FrameSrc []CSPSource
	// ImgSrc lists the sources of the img-src directive; nil omits the directive and an empty slice emits 'none'.
	ImgSrc []CSPSource
	// ManifestSrc lists the sources of the manifest-src directive; nil omits the directive and an empty slice emits 'none'.
	ManifestSrc []CSPSource
	// MediaSrc lists the sources of the media-src directive; nil omits the directive and an empty slice emits 'none'.
	MediaSrc []CSPSource
	// ObjectSrc lists the sources of the object-src directive; nil omits the directive and an empty slice emits 'none'.
	ObjectSrc []CSPSource
	// WorkerSrc lists the sources of the worker-src directive; nil omits the directive and an empty slice emits 'none'.
	WorkerSrc []CSPSource
	// BaseURI lists the sources of the base-uri directive; nil omits the directive and an empty slice emits 'none'.
	BaseURI []CSPSource
	// FormAction lists the sources of the form-action directive; nil omits the directive and an empty slice emits 'none'.
	FormAction []CSPSource
	// FrameAncestors lists the sources of the frame-ancestors directive; nil omits the directive and an empty slice emits 'none'.
	FrameAncestors []CSPSource
	// Sandbox emits the sandbox directive with the permissions given back; nil omits it and an empty slice
	// keeps every restriction. Only an enforced policy may declare it.
	Sandbox []CSPSandboxToken
	// UpgradeInsecureRequests makes the browser fetch the page's http URLs over https.
	// Only an enforced policy may set it.
	UpgradeInsecureRequests bool
	// ReportTo names the group that receives violation reports (report-to); empty omits it. The policy does
	// not send the Reporting-Endpoints header that defines the group.
	ReportTo CSPReportGroup
	// ReportURI lists up to 16 destinations for the report-uri directive; empty omits it.
	ReportURI []CSPReportURI
}

// CSPSandboxToken is one explicit permission granted back to a CSP sandbox.
type CSPSandboxToken string

const (
	// CSPSandboxDownloads lets the sandboxed document start file downloads.
	CSPSandboxDownloads CSPSandboxToken = "allow-downloads"
	// CSPSandboxForms lets the sandboxed document submit forms.
	CSPSandboxForms CSPSandboxToken = "allow-forms"
	// CSPSandboxModals lets the sandboxed document open modal dialogs, such as alert, confirm and print.
	CSPSandboxModals CSPSandboxToken = "allow-modals"
	// CSPSandboxOrientationLock lets the sandboxed document lock the screen orientation.
	CSPSandboxOrientationLock CSPSandboxToken = "allow-orientation-lock"
	// CSPSandboxPointerLock lets the sandboxed document use the Pointer Lock API.
	CSPSandboxPointerLock CSPSandboxToken = "allow-pointer-lock"
	// CSPSandboxPopups lets the sandboxed document open popups, for example with window.open or target=_blank.
	CSPSandboxPopups CSPSandboxToken = "allow-popups"
	// CSPSandboxPopupsEscape lets windows opened by the sandboxed document run without inheriting the sandbox.
	CSPSandboxPopupsEscape CSPSandboxToken = "allow-popups-to-escape-sandbox"
	// CSPSandboxPresentation lets the sandboxed document start a Presentation API session.
	CSPSandboxPresentation CSPSandboxToken = "allow-presentation"
	// CSPSandboxSameOrigin keeps the document's real origin, with its cookies and storage, instead of an opaque one.
	CSPSandboxSameOrigin CSPSandboxToken = "allow-same-origin"
	// CSPSandboxScripts lets the sandboxed document run scripts.
	CSPSandboxScripts CSPSandboxToken = "allow-scripts"
	// CSPSandboxStorageAccess lets the sandboxed document request storage access after a user gesture.
	CSPSandboxStorageAccess CSPSandboxToken = "allow-storage-access-by-user-activation"
	// CSPSandboxTopNavigation lets the sandboxed document navigate the top-level window.
	CSPSandboxTopNavigation CSPSandboxToken = "allow-top-navigation"
	// CSPSandboxTopNavigationActivation lets the document navigate the top-level window only after a user gesture.
	CSPSandboxTopNavigationActivation CSPSandboxToken = "allow-top-navigation-by-user-activation"
	// CSPSandboxTopNavigationCustomProtocols lets the document navigate to non-web protocols that other apps handle.
	CSPSandboxTopNavigationCustomProtocols CSPSandboxToken = "allow-top-navigation-to-custom-protocols"
)

// Validate accepts only supported content security policy sandbox tokens.
func (t CSPSandboxToken) Validate() error {
	switch t {
	case CSPSandboxDownloads, CSPSandboxForms, CSPSandboxModals, CSPSandboxOrientationLock, CSPSandboxPointerLock,
		CSPSandboxPopups, CSPSandboxPopupsEscape, CSPSandboxPresentation, CSPSandboxSameOrigin, CSPSandboxScripts,
		CSPSandboxStorageAccess, CSPSandboxTopNavigation, CSPSandboxTopNavigationActivation, CSPSandboxTopNavigationCustomProtocols:
		return nil
	}
	return safeerror.NewFault(fault.Invalid, "invalid content security policy sandbox token")
}

// CSPReportGroup names a Reporting-Endpoints group configured separately.
type CSPReportGroup string

// CSPReportURI is a legacy report-uri destination: an absolute HTTP(S) URL or
// absolute local path. Reporting endpoint handlers must be registered separately.
type CSPReportURI string

// Validate checks that the content security policy can be compiled.
func (p CSPPolicy) Validate() error { _, err := compileCSPPolicy(p, false); return err }

type compiledCSP struct {
	text  string
	nonce bool
}

func compileCSPPolicy(p CSPPolicy, reportOnly bool) (compiledCSP, error) {
	var result compiledCSP
	parts := make([]string, 0, 24)
	sourceCount := 0
	for _, directive := range []struct {
		name    string
		sources []CSPSource
	}{
		{"default-src", p.DefaultSrc}, {"script-src", p.ScriptSrc}, {"script-src-elem", p.ScriptSrcElem}, {"script-src-attr", p.ScriptSrcAttr},
		{"style-src", p.StyleSrc}, {"style-src-elem", p.StyleSrcElem}, {"style-src-attr", p.StyleSrcAttr},
		{"child-src", p.ChildSrc}, {"connect-src", p.ConnectSrc}, {"font-src", p.FontSrc}, {"frame-src", p.FrameSrc}, {"img-src", p.ImgSrc},
		{"manifest-src", p.ManifestSrc}, {"media-src", p.MediaSrc}, {"object-src", p.ObjectSrc}, {"worker-src", p.WorkerSrc},
		{"base-uri", p.BaseURI}, {"form-action", p.FormAction}, {"frame-ancestors", p.FrameAncestors},
	} {
		if directive.sources == nil {
			continue
		}
		sourceCount += len(directive.sources)
		if sourceCount > 256 {
			return compiledCSP{}, safeerror.NewFault(fault.Invalid, "content security policy exceeds its source bound")
		}
		values := make([]string, 0, len(directive.sources))
		seen := make(map[string]bool, len(directive.sources))
		for _, source := range directive.sources {
			if err := source.Validate(); err != nil {
				return compiledCSP{}, err
			}
			if source.text == "'none'" && len(directive.sources) != 1 {
				return compiledCSP{}, safeerror.NewFault(fault.Invalid, "CSP none must be the only source")
			}
			if source == CSPWasmUnsafeEval() && directive.name != "script-src" && directive.name != "default-src" {
				return compiledCSP{}, safeerror.NewFault(fault.Invalid, "CSP wasm-unsafe-eval requires script-src or default-src")
			}
			if directive.name == "frame-ancestors" && source.kind != cspHost && source.kind != cspScheme && source.text != "'self'" && source.text != "'none'" {
				return compiledCSP{}, safeerror.NewFault(fault.Invalid, "frame ancestors require host, scheme, self or none sources")
			}
			if source.kind == cspNonce {
				switch directive.name {
				case "default-src", "script-src", "script-src-elem", "style-src", "style-src-elem", "worker-src":
				default:
					return compiledCSP{}, safeerror.NewFault(fault.Invalid, "CSP nonce requires a script, style element or worker source directive")
				}
				result.nonce = true
			}
			if seen[source.text] {
				return compiledCSP{}, safeerror.NewFault(fault.Duplicate, "content security policy source is repeated")
			}
			seen[source.text] = true
			values = append(values, source.text)
		}
		if len(values) == 0 {
			values = append(values, "'none'")
		}
		parts = append(parts, directive.name+" "+strings.Join(values, " "))
	}
	if p.Sandbox != nil {
		if reportOnly {
			return compiledCSP{}, safeerror.NewFault(fault.Invalid, "CSP sandbox cannot run in report-only mode")
		}
		if len(p.Sandbox) > 32 {
			return compiledCSP{}, safeerror.NewFault(fault.Invalid, "CSP sandbox exceeds its token bound")
		}
		text := "sandbox"
		seen := make(map[CSPSandboxToken]bool)
		for _, token := range p.Sandbox {
			if err := token.Validate(); err != nil {
				return compiledCSP{}, err
			}
			if seen[token] {
				return compiledCSP{}, safeerror.NewFault(fault.Duplicate, "CSP sandbox token is repeated")
			}
			seen[token] = true
			text += " " + string(token)
		}
		parts = append(parts, text)
	}
	if p.UpgradeInsecureRequests {
		if reportOnly {
			return compiledCSP{}, safeerror.NewFault(fault.Invalid, "upgrade-insecure-requests requires an enforced policy")
		}
		parts = append(parts, "upgrade-insecure-requests")
	}
	if p.ReportTo != "" {
		if len(p.ReportTo) > 256 {
			return compiledCSP{}, safeerror.NewFault(fault.Invalid, "CSP report group exceeds its name bound")
		}
		for i := range len(p.ReportTo) {
			b := p.ReportTo[i]
			if !asciiLetter(b) && !(b >= '0' && b <= '9') && b != '-' && b != '_' {
				return compiledCSP{}, safeerror.NewFault(fault.Invalid, "invalid CSP report group")
			}
		}
		parts = append(parts, "report-to "+string(p.ReportTo))
	}
	if len(p.ReportURI) > 16 {
		return compiledCSP{}, safeerror.NewFault(fault.Invalid, "CSP report destinations exceed their bound")
	}
	if len(p.ReportURI) > 0 {
		values := make([]string, 0, len(p.ReportURI))
		seen := make(map[CSPReportURI]bool)
		for _, endpoint := range p.ReportURI {
			if !validCSPReportURI(string(endpoint)) {
				return compiledCSP{}, safeerror.NewFault(fault.Invalid, "invalid CSP report destination")
			}
			if seen[endpoint] {
				return compiledCSP{}, safeerror.NewFault(fault.Duplicate, "CSP report destination is repeated")
			}
			seen[endpoint] = true
			values = append(values, string(endpoint))
		}
		parts = append(parts, "report-uri "+strings.Join(values, " "))
	}
	result.text = strings.Join(parts, "; ")
	if result.text == "" || len(result.text)+strings.Count(result.text, "\x00")*(cspNonceSourceBytes-1) > MaxHeaderValueBytes {
		return compiledCSP{}, safeerror.NewFault(fault.Invalid, "content security policy is empty or exceeds its header bound")
	}
	return result, nil
}

func validCSPReportURI(text string) bool {
	if len(text) == 0 || len(text) > 2048 {
		return false
	}
	for i := range len(text) {
		if text[i] <= ' ' || text[i] >= 127 || strings.ContainsRune(";,\\", rune(text[i])) {
			return false
		}
	}
	u, err := url.Parse(text)
	if err != nil || u.User != nil || u.Fragment != "" || u.Opaque != "" {
		return false
	}
	if strings.HasPrefix(text, "/") {
		return !strings.HasPrefix(text, "//") && u.Host == "" && u.Scheme == ""
	}
	return (u.Scheme == "https" || u.Scheme == "http") && u.Hostname() != ""
}
