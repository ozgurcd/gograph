package precise

import (
	"go/types"
	"reflect"
	"sync"
	"unsafe"
)

// releaseLocalScopes drops the variables declared inside the functions of a
// type-checked package. go/types keeps them for as long as anything refers to
// one type of the package. In a large repository they take more memory than
// all exported types, and nothing looks up a local name once a package has
// been collected. go/types has no function for this.
//
// Without the expected fields, in some later Go version, the scopes stay and
// the results are the same.
func releaseLocalScopes(pkg *types.Package) {
	fields, ok := scopeFields()
	if !ok || pkg == nil {
		return
	}
	for i := range pkg.Scope().NumChildren() {
		file := pkg.Scope().Child(i)
		for j := range file.NumChildren() {
			function := file.Child(j)
			*(*map[string]types.Object)(unsafe.Add(unsafe.Pointer(function), fields.elems)) = nil
			*(*[]*types.Scope)(unsafe.Add(unsafe.Pointer(function), fields.children)) = nil
		}
		*(*[]*types.Scope)(unsafe.Add(unsafe.Pointer(file), fields.children)) = nil
	}
}

type scopeOffsets struct{ children, elems uintptr }

// scopeFields finds the private fields of types.Scope by name and type.
var scopeFields = sync.OnceValues(func() (scopeOffsets, bool) {
	scope := reflect.TypeFor[types.Scope]()
	childrenField, hasChildren := scope.FieldByName("children")
	elemsField, hasElems := scope.FieldByName("elems")
	ok := hasChildren && hasElems && childrenField.Type == reflect.TypeFor[[]*types.Scope]() &&
		elemsField.Type == reflect.TypeFor[map[string]types.Object]()
	return scopeOffsets{children: childrenField.Offset, elems: elemsField.Offset}, ok
})
