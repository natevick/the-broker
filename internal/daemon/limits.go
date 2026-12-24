package daemon

import (
	"fmt"
	"net/http"

	"broker/internal/jscompat"
)

const (
	maxExecBody       = 8 << 20
	maxBody           = 1 << 20
	maxReasonBytes    = 64 << 10
	maxWritePathBytes = 4096
	maxDiffedFile     = 8 << 20
)

func sendTooLarge(w http.ResponseWriter, message string) {
	sendJSON(w, http.StatusRequestEntityTooLarge, object("error", message))
}

func tooLargeText(limit int64) string {
	return fmt.Sprintf("The request is larger than %d bytes. NOT processed.", limit)
}

func withoutContent(req request) *jscompat.Object {
	rest := jscompat.NewObject()
	for _, key := range req.o.Keys() {
		value, _ := req.o.Get(key)
		carrier, isObject := value.(*jscompat.Object)
		if isObject && (key == "writeFile" || key == "policyWrite") {
			value = withoutKey(carrier, "content")
		}
		rest.Set(key, value)
	}
	return rest
}

func withoutKey(o *jscompat.Object, key string) *jscompat.Object {
	copied := o.Clone()
	copied.Delete(key)
	return copied
}

func execSizeError(req request) (string, bool, error) {
	rest, err := jscompat.Marshal(withoutContent(req))
	if err != nil {
		return "", false, err
	}
	if len(rest) > maxBody {
		return fmt.Sprintf("The request is larger than %d bytes without the content of its file. NOT processed.", maxBody), true, nil
	}
	if reason, _ := req.text("reason"); len(reason) > maxReasonBytes {
		return fmt.Sprintf("The reason is larger than %d bytes. NOT processed.", maxReasonBytes), true, nil
	}
	path, _ := writeFileFields(req)
	if text, _ := path.(string); len(text) > maxWritePathBytes {
		return fmt.Sprintf("The write path is longer than %d bytes. NOT processed.", maxWritePathBytes), true, nil
	}
	return "", false, nil
}
