package unfollowed

import (
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestPrint(t *testing.T)   { Print(io.Discard) }
func TestMarshal(t *testing.T) { Marshal() }
func TestServe(t *testing.T) {
	s := httptest.NewServer(Handler{})
	defer s.Close()
	_, _ = http.Get(s.URL)
}
func TestSort(t *testing.T)            { Sort() }
func TestDisplay(t *testing.T)         { display(Shown{}) }
func TestReflectConstant(t *testing.T) { ReflectConstant() }
func TestReflectComputed(t *testing.T) { ReflectComputed("ByName") }
func TestCover(t *testing.T)           { Cover() }
func TestDispatch(t *testing.T)        { dispatch(Possible{}) }
func TestPlain(t *testing.T)           { _ = Plain() }
