package meta

import "testing"

func TestCheckAttachmentURL(t *testing.T) {
	ok := []string{"https://scontent.xx.fbcdn.net/v/t1/a.jpg", "https://video.fbcdn.net/x", "https://cdn.fbsbx.com/y"}
	bad := []string{"http://scontent.xx.fbcdn.net/a", "https://evil.example/fbcdn.net", "https://fbcdn.net.evil.example/a", "https://127.0.0.1/a", "https://notfbcdn.net/a", "file:///etc/passwd"}
	for _, u := range ok {
		if err := checkAttachmentURL(u); err != nil {
			t.Errorf("%s: unexpected refusal: %v", u, err)
		}
	}
	for _, u := range bad {
		if err := checkAttachmentURL(u); err == nil {
			t.Errorf("%s: expected refusal", u)
		}
	}
}
