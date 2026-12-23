package call_manager

import (
	"net/url"
	"strings"
	"testing"
	"testing/synctest"

	"github.com/webitel/storage/pkg/sysurl"

	"github.com/webitel/call_center/model"
)

type stubSigner struct{}

func (stubSigner) Generate([]byte) (string, error) { return "sig", nil }

func (stubSigner) Valid(string, string) bool { return true }

func newRecordManager(t *testing.T) *CallManagerImpl {
	t.Helper()

	builder, err := sysurl.NewBuilder(stubSigner{})
	if err != nil {
		t.Fatal(err)
	}

	return &CallManagerImpl{sysurl: builder}
}

// recordName returns the raw and the decoded name parameter of a record link.
func recordName(t *testing.T, link string) (raw, decoded string) {
	t.Helper()

	_, query, _ := strings.Cut(link, "?")

	values, err := url.ParseQuery(query)
	if err != nil {
		t.Fatal(err)
	}

	_, raw, _ = strings.Cut(query, "&name=")
	raw, _, _ = strings.Cut(raw, "&")

	return raw, values.Get("name")
}

func TestRecordSessionURI(t *testing.T) {
	// synctest starts the clock at 2000-01-01 00:00:00 UTC.
	cases := []struct {
		name        string
		from        string
		destination string
		wantRaw     string
		wantName    string
	}{
		{
			name:        "plain numbers",
			from:        "100",
			destination: "380441234567",
			wantRaw:     "946684800_100_380441234567.mp3",
			wantName:    "946684800_100_380441234567.mp3",
		},
		{
			name:        "special characters",
			from:        "+380 44",
			destination: "a&id=1,b",
			wantRaw:     "946684800_%2B380%2044_a%26id%3D1%2Cb.mp3",
			wantName:    "946684800_+380 44_a&id=1,b.mp3",
		},
		{
			name:        "empty caller",
			destination: "200",
			wantRaw:     "946684800__200.mp3",
			wantName:    "946684800__200.mp3",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				link := newRecordManager(t).RecordSessionURI(1, "c1", tc.from, tc.destination)

				raw, name := recordName(t, link)
				if raw != tc.wantRaw {
					t.Errorf("raw name = %q, want %q", raw, tc.wantRaw)
				}

				if name != tc.wantName {
					t.Errorf("name = %q, want %q", name, tc.wantName)
				}

				if !strings.HasSuffix(link, "&.mp3") {
					t.Errorf("link = %q, want .mp3 format suffix", link)
				}
			})
		})
	}
}

func TestSetRecordings(t *testing.T) {
	cases := []struct {
		name      string
		all       bool
		mono      bool
		bridgeReq string
		stereo    string
	}{
		{name: "defaults", all: false, mono: false, bridgeReq: "true", stereo: "true"},
		{name: "record all mono", all: true, mono: true, bridgeReq: "false", stereo: "false"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			call := &CallImpl{id: "c1", cm: newRecordManager(t), callRequest: &model.CallRequest{Variables: map[string]string{
				"wbt_from_number": "100",
				"wbt_destination": "200",
			}}}

			call.SetRecordings(1, tc.all, tc.mono)

			apps := call.callRequest.Applications
			if len(apps) != 1 || apps[0].AppName != "wbt_record_session" {
				t.Fatalf("applications = %+v, want one wbt_record_session", apps)
			}

			if _, name := recordName(t, apps[0].Args); !strings.HasSuffix(name, "_100_200.mp3") {
				t.Errorf("name = %q, want suffix _100_200.mp3", name)
			}

			want := map[string]string{
				"RECORD_MIN_SEC":            "2",
				"recording_follow_transfer": "true",
				"RECORD_BRIDGE_REQ":         tc.bridgeReq,
				"media_bug_answer_req":      tc.bridgeReq,
				"RECORD_STEREO":             tc.stereo,
			}
			for k, v := range want {
				if got := call.callRequest.Variables[k]; got != v {
					t.Errorf("%s = %q, want %q", k, got, v)
				}
			}
		})
	}
}
