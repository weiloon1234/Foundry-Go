package retirement

import (
	"go/types"
	"sort"
	"strconv"
	"strings"
)

// signatureWriter spells a declaration's type for the recorded inventory. It
// leaves out what a compatible edit changes: parameter, result and type
// parameter names, and which alias spells a type. Named types carry their full
// package path; type parameters are written by position.
type signatureWriter struct {
	out strings.Builder
	// reach, when set, is told every named type the text names.
	reach func(*types.Named)
}

// funcSignature is a function or method: its type parameters with constraints,
// then its parameter and result types.
func funcSignature(reach func(*types.Named), sig *types.Signature) string {
	w := signatureWriter{reach: reach}
	w.typeParams(sig.TypeParams())
	w.signature(sig)
	return w.out.String()
}

// typeSignature is the type of a variable, constant, field or alias target.
func typeSignature(reach func(*types.Named), typ types.Type) string {
	w := signatureWriter{reach: reach}
	w.write(typ)
	return w.out.String()
}

// definedSignature is a defined type: its type parameters with constraints, then
// the word struct, the full interface or the underlying type. The fields of a
// struct are rows of their own.
func definedSignature(reach func(*types.Named), named *types.Named) string {
	w := signatureWriter{reach: reach}
	w.typeParams(named.TypeParams())
	if _, ok := named.Underlying().(*types.Struct); ok {
		w.out.WriteString("struct")
	} else {
		w.write(named.Underlying())
	}
	return w.out.String()
}

// aliasSignature is the resolved target of an alias, with the alias's own type
// parameters when it has any.
func aliasSignature(reach func(*types.Named), typ types.Type) string {
	w := signatureWriter{reach: reach}
	if alias, ok := typ.(*types.Alias); ok {
		w.typeParams(alias.TypeParams())
	}
	w.write(types.Unalias(typ))
	return w.out.String()
}

// fieldSignature is a field's type, whether it is embedded, and its tag.
func fieldSignature(reach func(*types.Named), field *types.Var, tag string) string {
	w := signatureWriter{reach: reach}
	if field.Embedded() {
		w.out.WriteString("embedded ")
	}
	w.write(field.Type())
	if tag != "" {
		w.out.WriteString(" " + strconv.Quote(tag))
	}
	return w.out.String()
}

func (w *signatureWriter) typeParams(list *types.TypeParamList) {
	if list.Len() == 0 {
		return
	}
	w.out.WriteString("[")
	for i := 0; i < list.Len(); i++ {
		if i > 0 {
			w.out.WriteString(", ")
		}
		w.out.WriteString("$" + strconv.Itoa(i) + " ")
		w.write(list.At(i).Constraint())
	}
	w.out.WriteString("]")
}

func (w *signatureWriter) write(typ types.Type) {
	typ = types.Unalias(typ)
	switch t := typ.(type) {
	case *types.Basic:
		switch t.Kind() {
		case types.Byte:
			w.out.WriteString("uint8")
		case types.Rune:
			w.out.WriteString("int32")
		default:
			w.out.WriteString(t.Name())
		}
	case *types.Named:
		if w.reach != nil {
			w.reach(t)
		}
		obj := t.Obj()
		if obj.Pkg() != nil {
			w.out.WriteString(obj.Pkg().Path() + ".")
		}
		w.out.WriteString(obj.Name())
		if args := t.TypeArgs(); args.Len() > 0 {
			w.out.WriteString("[")
			for i := 0; i < args.Len(); i++ {
				if i > 0 {
					w.out.WriteString(", ")
				}
				w.write(args.At(i))
			}
			w.out.WriteString("]")
		}
	case *types.TypeParam:
		w.out.WriteString("$" + strconv.Itoa(t.Index()))
	case *types.Pointer:
		w.out.WriteString("*")
		w.write(t.Elem())
	case *types.Slice:
		w.out.WriteString("[]")
		w.write(t.Elem())
	case *types.Array:
		w.out.WriteString("[" + strconv.FormatInt(t.Len(), 10) + "]")
		w.write(t.Elem())
	case *types.Map:
		w.out.WriteString("map[")
		w.write(t.Key())
		w.out.WriteString("]")
		w.write(t.Elem())
	case *types.Chan:
		switch t.Dir() {
		case types.SendOnly:
			w.out.WriteString("chan<- ")
		case types.RecvOnly:
			w.out.WriteString("<-chan ")
		default:
			w.out.WriteString("chan ")
		}
		w.write(t.Elem())
	case *types.Signature:
		w.out.WriteString("func")
		w.signature(t)
	case *types.Struct:
		w.out.WriteString("struct{")
		for i := 0; i < t.NumFields(); i++ {
			if i > 0 {
				w.out.WriteString("; ")
			}
			field := t.Field(i)
			if field.Embedded() {
				w.out.WriteString("embedded ")
			} else {
				w.out.WriteString(field.Name() + " ")
			}
			w.write(field.Type())
			if tag := t.Tag(i); tag != "" {
				w.out.WriteString(" " + strconv.Quote(tag))
			}
		}
		w.out.WriteString("}")
	case *types.Interface:
		w.iface(t)
	case *types.Union:
		terms := make([]string, t.Len())
		for i := range terms {
			term := signatureWriter{reach: w.reach}
			if t.Term(i).Tilde() {
				term.out.WriteString("~")
			}
			term.write(t.Term(i).Type())
			terms[i] = term.out.String()
		}
		sort.Strings(terms)
		w.out.WriteString(strings.Join(terms, "|"))
	case *types.Tuple:
		w.tuple(t, false)
	default:
		w.out.WriteString(typ.String())
	}
}

// signature writes the parameter and result lists of sig, without names.
func (w *signatureWriter) signature(sig *types.Signature) {
	w.out.WriteString("(")
	w.tuple(sig.Params(), sig.Variadic())
	w.out.WriteString(")")
	switch results := sig.Results(); results.Len() {
	case 0:
	case 1:
		w.out.WriteString(" ")
		w.write(results.At(0).Type())
	default:
		w.out.WriteString(" (")
		w.tuple(results, false)
		w.out.WriteString(")")
	}
}

func (w *signatureWriter) tuple(list *types.Tuple, variadic bool) {
	for i := 0; i < list.Len(); i++ {
		if i > 0 {
			w.out.WriteString(", ")
		}
		typ := list.At(i).Type()
		if variadic && i == list.Len()-1 {
			if slice, ok := typ.(*types.Slice); ok {
				w.out.WriteString("...")
				typ = slice.Elem()
			}
		}
		w.write(typ)
	}
}

// iface writes the complete method set, sorted, and every embedded element that
// restricts the type set (a union, a non-interface type or comparable), so that
// an added method or a changed constraint changes the text. An interface with
// elements and no methods, implicit as in [T ~int|~string] or explicit as in
// [T interface{ ~int|~string }], is written as its elements.
func (w *signatureWriter) iface(t *types.Interface) {
	var parts []string
	for i := 0; i < t.NumMethods(); i++ {
		method := t.Method(i)
		part := signatureWriter{reach: w.reach}
		if !method.Exported() && method.Pkg() != nil {
			part.out.WriteString(method.Pkg().Path() + ".")
		}
		part.out.WriteString(method.Name())
		part.signature(method.Type().(*types.Signature))
		parts = append(parts, part.out.String())
	}
	sort.Strings(parts)
	var elements []string
	for i := 0; i < t.NumEmbeddeds(); i++ {
		embedded := t.EmbeddedType(i)
		if inner, ok := types.Unalias(embedded).Underlying().(*types.Interface); ok && inner.IsMethodSet() {
			continue
		}
		elements = append(elements, typeSignature(w.reach, embedded))
	}
	sort.Strings(elements)
	parts = append(parts, elements...)
	if len(elements) > 0 && t.NumMethods() == 0 {
		w.out.WriteString(strings.Join(elements, "; "))
		return
	}
	w.out.WriteString("interface{" + strings.Join(parts, "; ") + "}")
}
