package hostinput

import "testing"

func TestUpdateHostSchema(t *testing.T) {
	p, e := ParseUpdate([]byte(`{"bindingId":false,"nodeId":"ignored","remark":"test","sniOverride":null,"confirmSharedPort":true,"portMove":"host","port":80}`))
	if e != nil || p.BindingID != nil || !p.Present["sniOverride"] || p.SNIOverride != nil || p.Present["allowInsecure"] || p.PortMove != "host" || !p.ConfirmSharedPort {
		t.Fatal(p, e)
	}
	p, e = ParseUpdate([]byte(`{}`))
	if e != nil || len(p.Present) != 0 {
		t.Fatal(p, e)
	}
	_, e = ParseUpdate([]byte(`{"remark":"","priority":-1,"enabled":null,"port":65536,"portMove":"other","confirmSharedPort":null,"serverDescription":"line\nbreak"}`))
	v, ok := e.(*ValidationError)
	if !ok || len(v.Issues) != 7 {
		t.Fatal(e)
	}
	for i, field := range []string{"remark", "priority", "enabled", "port", "portMove", "confirmSharedPort", "serverDescription"} {
		p := v.Issues[i]["path"].([]any)
		if p[0] != field {
			t.Fatal(p, field)
		}
	}
}
