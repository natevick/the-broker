package asks

import (
	"broker/internal/jscompat"
)

var pathRE = mustCompile(`^/ask(?:/([^/?#]*))?$`)

type HTTPResult struct {
	Status int
	Body   any
}

func IsRoute(method, url string) bool {
	m := pathRE.Exec(url)
	if m == nil {
		return false
	}
	if m.Groups[1] == nil {
		return method == "POST"
	}
	return method == "GET"
}

func errBody(msg string) *jscompat.Object {
	o := jscompat.NewObject()
	o.Set("error", msg)
	return o
}

func Handle(store *Store, url string, filer func() (Filer, bool), body func() ([]byte, error)) (HTTPResult, error) {
	m := pathRE.Exec(url)
	if m != nil && m.Groups[1] != nil {
		return show(store, *m.Groups[1]), nil
	}
	return fileAsk(store, filer, body)
}

func fileAsk(store *Store, filer func() (Filer, bool), body func() ([]byte, error)) (HTTPResult, error) {
	who, ok := filer()
	if !ok {
		return HTTPResult{403, errBody("could not identify the caller")}, nil
	}
	raw, err := body()
	if err != nil {
		return HTTPResult{}, err
	}
	input, err := jscompat.Parse(jscompat.DecodeUTF8(raw))
	if err != nil {
		return HTTPResult{400, errBody("ask must be JSON")}, nil
	}
	res, err := store.Submit(input, who)
	if err != nil {
		return HTTPResult{}, err
	}
	if !res.OK {
		return HTTPResult{res.Status, errBody(res.Error)}, nil
	}
	out := jscompat.NewObject()
	out.Set("id", res.ID)
	if res.Superseded != "" {
		out.Set("superseded", res.Superseded)
	}
	return HTTPResult{201, out}, nil
}

func show(store *Store, id string) HTTPResult {
	if !IDRE.Test(id) {
		return HTTPResult{400, errBody("id must be a 4-character ask id")}
	}
	if ask := store.Get(id); ask != nil {
		return HTTPResult{200, ask}
	}
	return HTTPResult{404, errBody("ask not found")}
}
