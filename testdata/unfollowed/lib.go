package unfollowed

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"reflect"
	"sort"
)

type Printed struct{}

func (Printed) String() string { return "s" }
func Print(w io.Writer)        { fmt.Fprint(w, Printed{}) }

type Encoded struct{}

func (Encoded) MarshalJSON() ([]byte, error) { return []byte("1"), nil }

type envelope struct{ Body []Encoded }

func Marshal() { _, _ = json.Marshal(envelope{Body: []Encoded{{}}}) }

type Handler struct{}

func (Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) { inner() }
func inner()                                                     {}

type List []int

func (l List) Len() int           { return len(l) }
func (l List) Less(i, j int) bool { return l[i] < l[j] }
func (l List) Swap(i, j int)      { l[i], l[j] = l[j], l[i] }
func Sort()                       { sort.Sort(List{2, 1}) }

// shower values reach fmt with an interface type of this repository.
type shower interface {
	fmt.Stringer
	Show()
}
type Shown struct{}

func (Shown) String() string { return "shown" }
func (Shown) Show()          {}
func display(s shower)       { _ = fmt.Sprint(s) }

// NotShown is never passed outside: it does not implement shower.
type NotShown struct{}

func (NotShown) String() string { return "no" }

type Named struct{}

func (Named) ByConstant() string { return "x" }
func (Named) ByOther() string    { return "x" }
func ReflectConstant()           { reflect.ValueOf(Named{}).MethodByName("ByConstant").Call(nil) }

type Computed struct{}

func (Computed) ByName() string { return "x" }
func ReflectComputed(name string) {
	v := reflect.ValueOf(Computed{})
	v.MethodByName(name).Call(nil)
}

type Covered struct{}

func (Covered) String() string { return "covered" }
func Cover()                   { c := Covered{}; fmt.Println(c, c.String()) }

// dispatched values are both printed and called through an interface, so the
// only selected path is a possible one.
type dispatched interface {
	fmt.Stringer
	Dispatch()
}
type Possible struct{}

func (Possible) String() string { return "possible" }
func (Possible) Dispatch()      {}
func dispatch(d dispatched)     { _ = d.String(); _ = fmt.Sprint(d) }

func Plain() int { return 1 }
