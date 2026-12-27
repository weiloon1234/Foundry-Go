package ormcore

import (
	"reflect"
	"strings"

	"github.com/weiloon1234/Foundry-Go/database/encrypted"
	"github.com/weiloon1234/Foundry-Go/value"
)

// EncryptedType recognizes the encrypted.Value contract without invoking user
// methods. Nullable wrappers retain the restriction of their underlying value.
// Every method is looked up by a constant name: a computed name makes the linker
// keep every exported method of every type in the program.
func EncryptedType(typ reflect.Type) bool {
	nullable := reflect.TypeFor[value.Nullable[int]]()
	for typ.PkgPath() == nullable.PkgPath() && strings.HasPrefix(typ.Name(), "Nullable[") {
		get, ok := typ.MethodByName("Get")
		if !ok {
			return false
		}
		typ = get.Type.Out(0)
	}
	seal, sealed := typ.MethodByName("Seal")
	open, opened := typ.MethodByName("Open")
	equal, compared := typ.MethodByName("Equal")
	if !sealed || !opened || !compared || seal.Type.NumOut() != 2 {
		return false
	}
	contract := reflect.TypeFor[encrypted.Value[encrypted.Text]]()
	sealContract, _ := contract.MethodByName("Seal")
	openContract, _ := contract.MethodByName("Open")
	equalContract, _ := contract.MethodByName("Equal")
	receiver := 1
	if typ.Kind() == reflect.Interface {
		receiver = 0
	}
	stored := seal.Type.Out(0)
	return encryptedMethod(seal.Type, sealContract.Type, receiver, stored) &&
		encryptedMethod(open.Type, openContract.Type, receiver, stored) &&
		encryptedMethod(equal.Type, equalContract.Type, receiver, stored)
}

// encryptedMethod compares a method after its receiver parameters with a method of
// encrypted.Value[encrypted.Text], in which encrypted.Text stands for the stored type.
func encryptedMethod(actual, contract reflect.Type, receiver int, stored reflect.Type) bool {
	if actual.NumIn() != contract.NumIn()+receiver || actual.NumOut() != contract.NumOut() {
		return false
	}
	example := reflect.TypeFor[encrypted.Text]()
	expected := func(t reflect.Type) reflect.Type {
		if t == example {
			return stored
		}
		return t
	}
	for i := range contract.NumIn() {
		if actual.In(i+receiver) != expected(contract.In(i)) {
			return false
		}
	}
	for i := range contract.NumOut() {
		if actual.Out(i) != expected(contract.Out(i)) {
			return false
		}
	}
	return true
}
