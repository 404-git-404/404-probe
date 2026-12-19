package protocol

import (
	"net/http"
	"reflect"
	"testing"
)

func TestTrafficFeaturesRoundTrip(t *testing.T) {
	h := http.Header{}
	for _, f := range reportFeatures {
		h.Set(f.name, f.value)
	}
	h.Set(SystemUpdateHeader, "1")
	h.Set(RootInventoryHeader, "1")
	original := h.Clone()
	PackFeatures(h)
	if want := "tcp,sys,q2,stage,targets,obj,ot,od"; h.Get(FeaturesHeader) != want || len(h) != 3 {
		t.Fatalf("packed headers: %v", h)
	}
	ExpandFeatures(h)
	h.Del(FeaturesHeader)
	if !reflect.DeepEqual(h, original) {
		t.Fatalf("unpacked %v, want %v", h, original)
	}

	h.Set(FeaturesHeader, "unknown,sys,q2")
	h.Set(SystemCheckHeader, "")
	h.Set(QualityVersionHeader, "1")
	ExpandFeatures(h)
	if h.Get(SystemCheckHeader) != "" || h.Get(QualityVersionHeader) != "1" {
		t.Fatalf("explicit headers overwritten: %v", h)
	}
}
