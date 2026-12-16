package vnime

import "testing"

func simulate(m Method, keys string) string {
	eng := New(m)
	var buf []rune
	for _, r := range keys {
		if r == '\b' {
			eng.Backspace()
			if len(buf) > 0 {
				buf = buf[:len(buf)-1]
			}
			continue
		}
		act, ok := eng.Feed(r)
		if !ok {
			buf = append(buf, r)
			continue
		}
		if act.Delete > len(buf) {
			act.Delete = len(buf)
		}
		buf = append(buf[:len(buf)-act.Delete], []rune(act.Insert)...)
	}
	return string(buf)
}

func TestMethodBasics(t *testing.T) {
	if got := Off.String(); got != "off" {
		t.Fatalf("Off.String() = %q", got)
	}
	if got := Telex.String(); got != "telex" {
		t.Fatalf("Telex.String() = %q", got)
	}
	if got := VNI.String(); got != "vni" {
		t.Fatalf("VNI.String() = %q", got)
	}
	if Off.Label() != "EN" || Telex.Label() != "TELEX" || VNI.Label() != "VNI" {
		t.Fatalf("unexpected labels: %q %q %q", Off.Label(), Telex.Label(), VNI.Label())
	}
	if Off.Next() != Telex || Telex.Next() != VNI || VNI.Next() != Off {
		t.Fatal("unexpected Next() cycle")
	}
	for _, tc := range []struct {
		in   string
		want Method
		ok   bool
	}{
		{"", Off, true},
		{"off", Off, true},
		{"  OFF ", Off, true},
		{"telex", Telex, true},
		{"Telex", Telex, true},
		{"vni", VNI, true},
		{"VNI", VNI, true},
		{"viqr", Off, false},
	} {
		got, ok := ParseMethod(tc.in)
		if got != tc.want || ok != tc.ok {
			t.Fatalf("ParseMethod(%q) = (%v, %v), want (%v, %v)", tc.in, got, ok, tc.want, tc.ok)
		}
	}
}

func TestTelexWordsAndTones(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		// Basic vowels, circumflex, breve, horn, d-stroke
		{"as af ar ax aj", "á à ả ã ạ"},
		{"aw aws awf awr awx awj", "ă ắ ằ ẳ ẵ ặ"},
		{"aa aas aaf aar aax aaj", "â ấ ầ ẩ ẫ ậ"},
		{"ee ees eef eer eex eej", "ê ế ề ể ễ ệ"},
		{"oo oos oof oor oox ooj", "ô ố ồ ổ ỗ ộ"},
		{"ow ows owf owr owx owj", "ơ ớ ờ ở ỡ ợ"},
		{"uw uws uwf uwr uwx uwj", "ư ứ ừ ử ữ ự"},
		{"dd ddi ddaaus", "đ đi đấu"},

		// Typing orders (tone before/after coda or vowel modifier)
		{"tieengs", "tiếng"},
		{"tieseng", "tiếng"},
		{"tieesng", "tiếng"},
		{"tienges", "tiếng"},
		{"Vieejt", "Việt"},
		{"Vieetj", "Việt"},
		{"toans", "toán"},
		{"toasn", "toán"},
		{"hofa", "hoà"},
		{"hoaf", "hoà"},
		{"khoef", "khoè"},
		{"khoer", "khoẻ"},
		{"thuyr", "thuỷ"},
		{"tuyf", "tuỳ"},
		{"mais", "mái"},
		{"masi", "mái"},
		{"baos", "báo"},
		{"meof", "mèo"},
		{"mias", "mía"},
		{"nois", "nói"},
		{"cuar", "của"},
		{"muas", "múa"},
		{"nuis", "núi"},
		{"ngoaif", "ngoài"},
		{"xoays", "xoáy"},
		{"khuyur", "khuỷu"},
		{"hoangf", "hoàng"},
		{"tuaanf", "tuần"},
		{"chuaanr", "chuẩn"},
		{"buyts", "buýt"},
		{"muoons", "muốn"},
		{"buooir", "buổi"},
		{"hoawcj", "hoặc"},
		{"xoaawns", "xoắn"},
		{"quawnf", "quằn"},
		{"khuaays", "khuấy"},

		// ươ / uơ / ưa / ưu / qu / gi
		{"nguowif", "người"},
		{"nguoifw", "người"},
		{"nguoiwf", "người"},
		{"nuowcs", "nước"},
		{"dduowcj", "được"},
		{"ddwocj", "được"},
		{"duowcdj", "được"},
		{"thuowr", "thuở"},
		{"cuowif", "cười"},
		{"muwa", "mưa"},
		{"muaw", "mưa"},
		{"cuwar", "cửa"},
		{"cuawr", "cửa"},
		{"giuwax", "giữa"},
		{"giuawx", "giữa"},
		{"huowu", "hươu"},
		{"huouw", "hươu"},
		{"cuuws", "cứu"},
		{"cuwus", "cứu"},
		{"guwir", "gửi"},
		{"guiwr", "gửi"},
		{"quar", "quả"},
		{"quys", "quý"},
		{"quoocs", "quốc"},
		{"quowr", "quở"},
		{"quawm", "quăm"},
		{"quw", "quw"},
		{"gias", "giá"},
		{"giowf", "giờ"},
		{"giuwx", "giữ"},
		{"giuowngf", "giường"},
		{"gif", "gì"},
		{"gifn", "gìn"},
		{"gir", "gỉ"},
		{"gifa", "già"},

		// Standalone w and W
		{"w", "ư"},
		{"W", "Ư"},
		{"tw", "tư"},
		{"ww", "w"},
		{"WW", "W"},
		{"tww", "tw"},
		{"ddwocj", "được"},

		// Tone replacement and z clear
		{"tosf", "tò"},
		{"tofs", "tó"},
		{"toansz", "toan"},
		{"z", "z"},

		// Double-key undo
		{"ass", "as"},
		{"tooiss", "tôis"},
		{"aaa", "aa"},
		{"eee", "ee"},
		{"ooo", "oo"},
		{"booong", "boong"},
		{"ddd", "dd"},
		{"didd", "did"},
		{"aww", "aw"},
		{"oww", "ow"},
		{"uww", "uw"},
		{"tuoww", "tuow"},

		// Case preservation
		{"CHAO", "CHAO"},
		{"CHAOF", "CHÀO"},
		{"Vieejt Nam", "Việt Nam"},
		{"DDAAU", "ĐÂU"},
		{"DDooj", "Độ"},

		// Abbreviations without vowels stay stroked
		{"ddc", "đc"},
		{"ddk", "đk"},
		{"ddt", "đt"},
	}

	for _, tc := range cases {
		if got := simulate(Telex, tc.in); got != tc.want {
			t.Errorf("Telex %q -> %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestVNIWordsAndTones(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"a1 a2 a3 a4 a5", "á à ả ã ạ"},
		{"a8 a81 a82", "ă ắ ằ"},
		{"a6 a61 o6 o62 e6 e65", "â ấ ô ồ ê ệ"},
		{"o7 o71 u7 u73", "ơ ớ ư ử"},
		{"d9 d9i d9a6u1", "đ đi đấu"},
		{"tie6ng1 Vie6t5", "tiếng Việt"},
		{"ngu7o7i2", "người"},
		{"nguo7i2", "người"},
		{"nu7o7c1", "nước"},
		{"d9uo7c5", "được"},
		{"hoac85", "hoặc"},
		{"mu7a giu7a4", "mưa giữa"},
		{"quoc61", "quốc"},
		{"quo7", "quơ"},
		{"qua8n2", "quằn"},
		{"gia8c5", "giặc"},
		{"cu7u1 huo7u", "cứu hươu"},
		{"toan1", "toán"},
		{"toan10", "toan"},
		{"a12", "à"},
		{"a11", "a1"},
		{"a66", "a6"},
		{"o77", "o7"},
		{"a88", "a8"},
		{"d99", "d9"},
		{"d9uo7ng2", "đường"},
		{"123 a9 b1", "123 a9 b1"},
		{"qu7", "qu7"},
		{"7", "7"},
	}

	for _, tc := range cases {
		if got := simulate(VNI, tc.in); got != tc.want {
			t.Errorf("VNI %q -> %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestEnglishAutoRestore(t *testing.T) {
	words := []string{
		"work", "word", "world", "what", "when", "where", "with",
		"book", "look", "good", "cool", "merge", "terminal",
		"linux", "code", "google", "console", "docker", "windows",
		"fast", "first", "fix", "please", "from", "just",
	}
	for _, w := range words {
		if got := simulate(Telex, w); got != w {
			t.Errorf("Telex English word %q -> %q, want %q", w, got, w)
		}
		if got := simulate(VNI, w); got != w {
			t.Errorf("VNI English word %q -> %q, want %q", w, got, w)
		}
	}

	sentence := "work on terminal with linux and code, google fast!"
	if got := simulate(Telex, sentence); got != sentence {
		t.Errorf("sentence %q -> %q", sentence, got)
	}
}

func TestBackspaceAndReset(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"toans\b", "toá"},
		{"toans\bc", "toác"},
		{"tieeng\b\bs", "tiế"},
		{"dduowcj\b", "đượ"},
		{"ass\b", "a"},
		{"ass\bs", "á"},
		{"booo\bo", "bô"},
		{"work\b\b\b\btoan", "toan"},
		{"chào bạn", "chào bạn"},
	}
	for _, tc := range cases {
		if got := simulate(Telex, tc.in); got != tc.want {
			t.Errorf("Backspace %q -> %q, want %q", tc.in, got, tc.want)
		}
	}

	eng := New(Telex)
	if act, ok := eng.Feed('a'); ok || act != (Action{}) {
		t.Fatalf("unexpected first char action: %+v %v", act, ok)
	}
	eng.Reset()
	if act, ok := eng.Feed('s'); ok || act != (Action{}) {
		t.Fatalf("after Reset, 's' should not tone previous word: %+v %v", act, ok)
	}
	eng.SetMethod(Off)
	if act, ok := eng.Feed('a'); ok || act != (Action{}) {
		t.Fatalf("Off mode should pass through: %+v %v", act, ok)
	}
}
