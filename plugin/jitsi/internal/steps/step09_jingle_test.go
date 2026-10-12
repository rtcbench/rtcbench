package steps

import (
	"encoding/xml"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/rtcbench/rtcbench/pkg/log"
	"github.com/rtcbench/rtcbench/plugin/jitsi/internal/httpxml"
	"github.com/rtcbench/rtcbench/plugin/jitsi/internal/model"
)

func TestDiscoAdvertisesTransportCC(t *testing.T) {
	type response struct {
		ID       string         `xml:"id,attr"`
		Type     string         `xml:"type,attr"`
		Features []DiscoFeature `xml:"query>feature"`
	}
	responses := make(chan response, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			IQ response `xml:"iq"`
		}
		if err := xml.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("decode disco response: %v", err)
			http.Error(w, "invalid XML", http.StatusBadRequest)
			return
		}
		select {
		case responses <- body.IQ:
		default:
			t.Error("unexpected extra BOSH request")
			http.Error(w, "unexpected request", http.StatusBadRequest)
			return
		}
		fmt.Fprint(w, `<body><jingle sid='offer' initiator='focus'/></body>`)
	}))
	defer server.Close()
	l := log.NewRegistry(nil, nil).NewLogger("jitsi", "")
	state := &model.ConnectionState{
		Log:                 l,
		BOSHSender:          httpxml.NewBOSHSender(l),
		BoshURL:             server.URL,
		Jid:                 "bot@example.test/resource",
		PendingBOSHResponse: `<iq from='focus' id='disco'><query xmlns='http://jabber.org/protocol/disco#info'/></iq>`,
	}
	if err := Step09_WaitForJingleOffer(state); err != nil {
		t.Fatal(err)
	}
	var got response
	select {
	case got = <-responses:
	default:
		t.Fatal("no disco response sent")
	}
	if got.Type != "result" || got.ID != "disco" {
		t.Fatalf("unexpected disco response: %+v", got)
	}
	for _, feature := range got.Features {
		if feature.Var == "http://jitsi.org/tcc" {
			return
		}
	}
	t.Fatal("disco response does not advertise Jicofo's transport-cc capability")
}
