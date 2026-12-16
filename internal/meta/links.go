package meta

import (
	"encoding/json"
	"fmt"
	"net/url"
	"regexp"
	"strings"
	"unicode"

	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/armadilloutil"
	"go.mau.fi/whatsmeow/proto/waArmadilloXMA"
	"go.mau.fi/whatsmeow/proto/waConsumerApplication"
	"go.mau.fi/whatsmeow/proto/waMediaTransport"
	"go.mau.fi/whatsmeow/proto/waMsgApplication"

	"go.mau.fi/mautrix-meta/pkg/messagix/bloks"
	"go.mau.fi/mautrix-meta/pkg/messagix/table"
)

var httpURLFindRe = regexp.MustCompile(`(?i)https?://[^\s<>"'\]\)]+`)

func hasControlChars(s string) bool {
	for _, r := range s {
		if unicode.IsControl(r) {
			return true
		}
	}
	return false
}

func safeURLSegment(s string, allowSlash bool) string {
	if s == "" || hasControlChars(s) || strings.ContainsAny(s, " \t\r\n?#\\") {
		return ""
	}
	if !allowSlash && strings.ContainsRune(s, '/') {
		return ""
	}
	return s
}

func isHTTPURL(raw string) bool {
	raw = strings.TrimSpace(raw)
	if raw == "" || hasControlChars(raw) {
		return false
	}
	u, err := url.Parse(raw)
	if err != nil {
		return false
	}
	s := strings.ToLower(u.Scheme)
	return (s == "http" || s == "https") && u.Host != ""
}

func trimURLPunct(raw string) string {
	return strings.TrimRight(strings.TrimSpace(raw), ".,;:!?)>\"'")
}

// extractURLFromText finds the first valid http(s) URL in text and normalizes it.
func extractURLFromText(text string) string {
	for _, m := range httpURLFindRe.FindAllString(text, -1) {
		if cleaned := cleanShareURL(trimURLPunct(m)); cleaned != "" {
			return cleaned
		}
	}
	return ""
}

// cleanShareURL unwraps Facebook link shims (/l.php?u=...) and translates
// supported fb:// deep links to https://www.facebook.com/... URLs. Non-HTTP(S)
// URLs (e.g. javascript:, file:) return "".
func cleanShareURL(raw string) string {
	return cleanShareURLDepth(raw, 0)
}

func cleanShareURLDepth(raw string, depth int) string {
	if depth > 2 {
		return ""
	}
	raw = strings.TrimSpace(raw)
	if raw == "" || hasControlChars(raw) {
		return ""
	}
	parsed, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	scheme := strings.ToLower(parsed.Scheme)
	if scheme == "fb" {
		if conv := convertFBSchemeURL(parsed); conv != "" && conv != raw {
			return cleanShareURLDepth(conv, depth+1)
		}
		return ""
	}
	if scheme != "http" && scheme != "https" || parsed.Host == "" {
		return ""
	}
	host := strings.ToLower(parsed.Hostname())
	if (host == "facebook.com" || strings.HasSuffix(host, ".facebook.com")) && parsed.Path == "/l.php" {
		if target := parsed.Query().Get("u"); target != "" && target != raw {
			if cleaned := cleanShareURLDepth(target, depth+1); cleaned != "" {
				return cleaned
			}
		}
	}
	return raw
}

func convertFBSchemeURL(u *url.URL) string {
	q := u.Query()
	for _, key := range []string{"href", "url", "u"} {
		if v := strings.TrimSpace(q.Get(key)); v != "" {
			if strings.HasPrefix(v, "/") {
				return "https://www.facebook.com" + v
			}
			if isHTTPURL(v) {
				return v
			}
		}
	}
	host := strings.ToLower(u.Host)
	path := strings.Trim(u.Path, "/")
	safeSeg := func(s string) string {
		return safeURLSegment(s, true)
	}
	switch host {
	case "reel", "reels":
		if id := safeSeg(path); id != "" {
			return "https://www.facebook.com/reel/" + id
		}
	case "video":
		id := safeSeg(firstNonEmpty(path, q.Get("id"), q.Get("v")))
		if id != "" {
			return "https://www.facebook.com/watch/?v=" + id
		}
	case "event", "events":
		id := safeSeg(firstNonEmpty(path, q.Get("id")))
		if id != "" {
			return "https://www.facebook.com/events/" + id
		}
	case "group", "groups":
		if gid := safeSeg(path); gid != "" {
			return "https://www.facebook.com/groups/" + gid
		}
	case "photo", "feed", "post", "profile", "page", "story":
		id := safeSeg(firstNonEmpty(path, q.Get("id"), q.Get("fbid"), q.Get("story_fbid")))
		if id != "" {
			return "https://www.facebook.com/" + id
		}
	}
	return ""
}

func hostLabel(rawURL string) string {
	u, err := url.Parse(rawURL)
	if err != nil || u.Host == "" {
		return ""
	}
	h := strings.ToLower(u.Hostname())
	h = strings.TrimPrefix(h, "www.")
	h = strings.TrimPrefix(h, "m.")
	h = strings.TrimPrefix(h, "l.")
	h = strings.TrimPrefix(h, "lm.")
	if h == "fb.watch" || h == "fb.com" || h == "facebook.com" || strings.HasSuffix(h, ".facebook.com") {
		return "facebook.com"
	}
	return h
}

func inferLinkKind(rawURL string) string {
	u, err := url.Parse(rawURL)
	if err != nil || u.Host == "" {
		return "Shared link"
	}
	h := strings.ToLower(u.Hostname())
	p := strings.ToLower(u.Path)
	switch {
	case h == "fb.watch":
		return "Facebook video"
	case h == "facebook.com" || h == "fb.com" || strings.HasSuffix(h, ".facebook.com"):
		switch {
		case strings.Contains(p, "/reel"):
			return "Facebook reel"
		case strings.Contains(p, "/watch") || strings.Contains(p, "/videos"):
			return "Facebook video"
		case strings.Contains(p, "/groups/"):
			return "Facebook group post"
		case strings.Contains(p, "/events/"):
			return "Facebook event"
		case strings.Contains(p, "/stories/"):
			return "Facebook story"
		default:
			return "Facebook post"
		}
	case h == "instagram.com" || strings.HasSuffix(h, ".instagram.com"):
		if strings.Contains(p, "/reel") {
			return "Instagram reel"
		}
		return "Instagram post"
	case h == "threads.net" || h == "threads.com" || strings.HasSuffix(h, ".threads.net") || strings.HasSuffix(h, ".threads.com"):
		return "Threads post"
	}
	return "Shared link"
}

type xmaTemplateDataclass struct {
	Content struct {
		CustomTemplateData *struct {
			Payload string `json:"payload"`
		} `json:"custom_template_data"`
	} `json:"content"`
}

func findBloksCall(node *bloks.BloksScriptNode, fn bloks.BloksFunctionID) *bloks.BloksScriptFuncall {
	if node == nil {
		return nil
	}
	call, ok := node.Content.(*bloks.BloksScriptFuncall)
	if !ok {
		return nil
	}
	if call.Function == fn {
		return call
	}
	for idx := range call.Args {
		if found := findBloksCall(&call.Args[idx], fn); found != nil {
			return found
		}
	}
	return nil
}

func findBloksOnClick(comp *bloks.BloksTreeComponent, fn bloks.BloksFunctionID) *bloks.BloksScriptFuncall {
	if comp == nil {
		return nil
	}
	script := comp.GetScript("on_click")
	if script == nil {
		return nil
	}
	return findBloksCall(&script.AST, fn)
}

func extractBloksXMA(dataclass string) (linkURL, imageURL, title, subtitle string) {
	if strings.TrimSpace(dataclass) == "" {
		return "", "", "", ""
	}
	var dc xmaTemplateDataclass
	var bundle bloks.BloksBundle
	if err := json.Unmarshal([]byte(dataclass), &dc); err != nil || dc.Content.CustomTemplateData == nil {
		return "", "", "", ""
	}
	if err := json.Unmarshal([]byte(dc.Content.CustomTemplateData.Payload), &bundle); err != nil {
		return "", "", "", ""
	}
	texts := bundle.FindDescendants(func(comp *bloks.BloksTreeComponent) bool {
		return comp.ComponentID == "bk.components.Text"
	})
	var lines []string
	for _, t := range texts {
		str := strings.TrimSpace(t.GetAttribute("text"))
		if str == "" {
			continue
		}
		isButton := t.FindAncestor(func(comp *bloks.BloksTreeComponent) bool {
			return findBloksOnClick(comp, "bk.action.xs.SendTextMessageCTA") != nil
		}) != nil
		if !isButton {
			lines = append(lines, str)
		}
	}
	if len(lines) > 0 {
		title = lines[0]
	}
	if len(lines) > 1 {
		subtitle = lines[1]
	}
	bundle.FindDescendant(func(comp *bloks.BloksTreeComponent) bool {
		if call := findBloksOnClick(comp, "bk.action.navigation.OpenUrlV2"); call != nil && len(call.Args) > 0 {
			if lit, ok := call.Args[0].Content.(*bloks.BloksScriptLiteral); ok {
				if s, ok := lit.Value().(string); ok {
					linkURL = cleanShareURL(s)
				}
			}
		}
		return linkURL != ""
	})
	if imgComp := bundle.FindDescendant(func(comp *bloks.BloksTreeComponent) bool {
		return comp.ComponentID == "bk.components.Image"
	}); imgComp != nil {
		if cand := strings.TrimSpace(imgComp.GetAttribute("url")); isHTTPURL(cand) {
			imageURL = cand
		}
	}
	return linkURL, imageURL, title, subtitle
}

func dedupeSubtitle(author, title, subtitle string) string {
	subtitle = strings.TrimSpace(subtitle)
	if subtitle == "" || subtitle == title || subtitle == author {
		return ""
	}
	return subtitle
}

func formatLinksSummary(body string, links []LinkPreview) string {
	var parts []string
	body = strings.TrimSpace(body)
	if body != "" {
		parts = append(parts, body)
	}
	for _, lp := range links {
		var segs []string
		head := firstNonEmpty(lp.Title, lp.Author)
		if head != "" {
			segs = append(segs, head)
		}
		if lp.URL != "" && (body == "" || !strings.Contains(body, lp.URL)) && lp.URL != head {
			segs = append(segs, lp.URL)
		}
		if len(segs) > 0 {
			parts = append(parts, strings.Join(segs, " - "))
		} else {
			parts = append(parts, "[shared link or post]")
		}
	}
	return strings.TrimSpace(strings.Join(parts, "\n"))
}

func plainXMAsOf(wm *table.WrappedMessage, mediaOut *[]Media) ([]LinkPreview, []string) {
	if len(wm.XMAAttachments) == 0 {
		return nil, nil
	}
	var links []LinkPreview
	var extra []string
	for _, att := range wm.XMAAttachments {
		if att == nil || att.LSInsertXmaAttachment == nil {
			continue
		}
		if att.CTA != nil && strings.HasPrefix(att.CTA.Type_, "xma_rtc_") {
			extra = append(extra, firstNonEmpty(att.TitleText, "[call]"))
			continue
		}
		if att.CTA != nil && att.CTA.Type_ == "xma_live_location_sharing" {
			extra = append(extra, "[location]")
			continue
		}

		bloksURL, bloksImg, bloksTitle, bloksSub := extractBloksXMA(att.XmaDataclass)
		var urlCandidates []string
		if att.CTA != nil {
			urlCandidates = append(urlCandidates, att.CTA.ActionUrl, att.CTA.NativeUrl, extractURLFromText(att.CTA.ActionContentBlob))
		}
		urlCandidates = append(urlCandidates, att.ActionUrl, bloksURL)
		resolved := ""
		for _, c := range urlCandidates {
			if u := cleanShareURL(c); u != "" {
				resolved = u
				break
			}
		}
		if resolved == "" && (att.TitleText != "" || att.SubtitleText != "" || att.HeaderTitle != "") {
			resolved = extractURLFromText(wm.Text)
		}
		if resolved == "" {
			tid := att.TargetId
			if tid == 0 && att.CTA != nil {
				tid = att.CTA.TargetId
			}
			if tid > 0 {
				resolved = fmt.Sprintf("https://www.facebook.com/%d", tid)
			}
		}

		author := strings.TrimSpace(firstNonEmpty(att.HeaderTitle, att.HeaderSubtitleText))
		title := strings.TrimSpace(firstNonEmpty(att.TitleText, att.GatingTitle, bloksTitle))
		subtitle := dedupeSubtitle(author, title, firstNonEmpty(att.SubtitleText, att.DescriptionText, att.CaptionBodyText, att.BodyText, bloksSub))
		source := strings.TrimSpace(firstNonEmpty(att.SourceText, att.AttributionAppName, att.FooterTitle, hostLabel(resolved)))
		kind := "Shared link"
		if resolved != "" {
			kind = inferLinkKind(resolved)
		} else if att.TargetId > 0 || strings.Contains(strings.ToLower(source), "facebook") || strings.Contains(strings.ToLower(att.XMATypeOne), "fb") {
			kind = "Facebook post"
		}

		mediaIdx := -1
		if !wm.IsUnsent {
			cands := []string{att.PreviewUrlLarge, att.PreviewUrl, att.ImageUrl, att.PreviewUrlFallback, att.ImageUrlFallback, bloksImg}
			var primary, fallback string
			for _, cand := range cands {
				if !isHTTPURL(cand) || checkAttachmentURL(cand) != nil {
					continue
				}
				if primary == "" {
					primary = cand
				} else if cand != primary && fallback == "" {
					fallback = cand
				}
			}
			if primary == "" {
				primary = firstNonEmpty(att.PreviewUrlLarge, att.PreviewUrl, att.ImageUrl, att.PreviewUrlFallback, att.ImageUrlFallback, bloksImg)
			}
			if isHTTPURL(primary) {
				md := plainMedia(
					MediaImage,
					att.AttachmentFbid,
					primary,
					firstNonEmpty(att.PreviewUrlMimeType, "image/jpeg"),
					att.PreviewWidth,
					att.PreviewHeight,
					0,
					"",
				)
				md.fallbackURL = fallback
				*mediaOut = append(*mediaOut, md)
				mediaIdx = len(*mediaOut) - 1
			}
		}

		if resolved == "" && title == "" && subtitle == "" && author == "" && mediaIdx < 0 {
			extra = append(extra, "[shared link or post]")
			continue
		}
		links = append(links, LinkPreview{
			URL:        resolved,
			Title:      title,
			Subtitle:   subtitle,
			Author:     author,
			Source:     source,
			Kind:       kind,
			MediaIndex: mediaIdx,
		})
	}
	return links, extra
}

func armadilloTargetKind(tt waArmadilloXMA.ExtendedContentMessage_ExtendedContentType, resolvedURL string) string {
	switch tt {
	case waArmadilloXMA.ExtendedContentMessage_FB_SHORT:
		return "Facebook reel"
	case waArmadilloXMA.ExtendedContentMessage_FB_FEED_VIDEO_SHARE:
		return "Facebook video"
	case waArmadilloXMA.ExtendedContentMessage_FB_GROUP_POST:
		return "Facebook group post"
	case waArmadilloXMA.ExtendedContentMessage_FB_EVENT:
		return "Facebook event"
	case waArmadilloXMA.ExtendedContentMessage_FB_STORY_SHARE,
		waArmadilloXMA.ExtendedContentMessage_FB_STORY_REPLY,
		waArmadilloXMA.ExtendedContentMessage_FB_STORY_MENTION:
		return "Facebook story"
	case waArmadilloXMA.ExtendedContentMessage_FB_FEED_SHARE,
		waArmadilloXMA.ExtendedContentMessage_FB_POST_MENTION,
		waArmadilloXMA.ExtendedContentMessage_FB_COMMENT_MENTION_SHARE,
		waArmadilloXMA.ExtendedContentMessage_FB_PROFILE_DIRECTORY_ITEM:
		return "Facebook post"
	case waArmadilloXMA.ExtendedContentMessage_MSG_IG_MEDIA_SHARE,
		waArmadilloXMA.ExtendedContentMessage_IG_SINGLE_IMAGE_POST_SHARE,
		waArmadilloXMA.ExtendedContentMessage_IG_MULTIPOST_SHARE,
		waArmadilloXMA.ExtendedContentMessage_IG_SINGLE_VIDEO_POST_SHARE,
		waArmadilloXMA.ExtendedContentMessage_IG_CLIPS_SHARE:
		return "Instagram post"
	case waArmadilloXMA.ExtendedContentMessage_MSG_THREADS_POST_SHARE:
		return "Threads post"
	}
	if resolvedURL != "" {
		return inferLinkKind(resolvedURL)
	}
	return "Shared link"
}

func defaultSourceForTarget(tt waArmadilloXMA.ExtendedContentMessage_ExtendedContentType) string {
	name := tt.String()
	switch {
	case strings.HasPrefix(name, "FB_"):
		return "facebook.com"
	case strings.HasPrefix(name, "IG_") || strings.Contains(name, "_IG_"):
		return "instagram.com"
	case strings.Contains(name, "THREADS"):
		return "threads.net"
	}
	return ""
}

func isArmadilloCallTarget(tt waArmadilloXMA.ExtendedContentMessage_ExtendedContentType) bool {
	return strings.HasPrefix(tt.String(), "RTC_")
}

func isArmadilloFacebookTarget(tt waArmadilloXMA.ExtendedContentMessage_ExtendedContentType) bool {
	return strings.HasPrefix(tt.String(), "FB_")
}

func isArmadilloInstagramTarget(tt waArmadilloXMA.ExtendedContentMessage_ExtendedContentType) bool {
	s := tt.String()
	return strings.HasPrefix(s, "IG_") || s == "MSG_IG_MEDIA_SHARE"
}

func decodeArmadilloPreviewMedia(ecm *waArmadilloXMA.ExtendedContentMessage) []Media {
	for _, rawPreview := range ecm.GetPreviews() {
		img, err := armadilloutil.Unmarshal(&waMediaTransport.ImageTransport{}, rawPreview, 2)
		if err != nil {
			continue
		}
		transport := img.GetIntegral().GetTransport()
		if transport.GetIntegral().GetDirectPath() == "" {
			continue
		}
		m := waMediaFromTransport(MediaImage, transport, whatsmeow.MediaImage)
		m.Width = int(img.GetAncillary().GetWidth())
		m.Height = int(img.GetAncillary().GetHeight())
		return []Media{m}
	}
	return nil
}

func decodeArmadilloStoryReply(ecm *waArmadilloXMA.ExtendedContentMessage) (body string, att []Media) {
	if len(ecm.GetAssociatedMessage().GetPayload()) == 0 {
		return "", nil
	}
	var assocMsg waMsgApplication.MessageApplication
	if _, err := armadilloutil.Unmarshal(&assocMsg, ecm.AssociatedMessage, 2); err != nil {
		return "", nil
	}
	sub := assocMsg.GetPayload().GetSubProtocol().GetConsumerMessage()
	if len(sub.GetPayload()) == 0 {
		return "", nil
	}
	var consMsg waConsumerApplication.ConsumerApplication
	if _, err := armadilloutil.Unmarshal(&consMsg, sub, 1); err != nil {
		return "", nil
	}
	text, b, media, _ := fbMessageContentWithLinks(&consMsg)
	return firstNonEmpty(b, text), media
}

func armadilloExtendedContent(ecm *waArmadilloXMA.ExtendedContentMessage) (text, body string, att []Media, links []LinkPreview) {
	if ecm == nil {
		return "[unsupported message]", "", nil, nil
	}
	tt := ecm.GetTargetType()
	if isArmadilloCallTarget(tt) {
		lbl := firstNonEmpty(ecm.GetTitleText(), "[call]")
		return lbl, lbl, nil, nil
	}
	if tt == waArmadilloXMA.ExtendedContentMessage_MSG_LOCATION_SHARING ||
		tt == waArmadilloXMA.ExtendedContentMessage_MSG_LOCATION_SHARING_V2 {
		return "[location]", "[location]", nil, nil
	}
	for _, cta := range ecm.GetCtas() {
		if parsed, err := url.Parse(cta.GetNativeURL()); err == nil && parsed.Scheme == "messenger" && parsed.Host == "location_share" {
			return "[location]", "[location]", nil, nil
		}
	}

	body = strings.TrimSpace(ecm.GetMessageText())
	if tt == waArmadilloXMA.ExtendedContentMessage_FB_STORY_REPLY {
		replyBody, replyAtt := decodeArmadilloStoryReply(ecm)
		if replyBody != "" {
			body = replyBody
		}
		att = append(att, replyAtt...)
	}

	bloksURL, _, bloksTitle, bloksSub := extractBloksXMA(ecm.GetXmaDataclass())
	resolved := ""
	for _, cta := range ecm.GetCtas() {
		for _, cand := range []string{cta.GetActionURL(), cta.GetNativeURL(), extractURLFromText(cta.GetActionContentBlob())} {
			if u := cleanShareURL(cand); u != "" {
				resolved = u
				break
			}
		}
		if resolved != "" {
			break
		}
	}
	if resolved == "" {
		resolved = extractURLFromText(ecm.GetMessageText())
	}
	if resolved == "" {
		resolved = bloksURL
	}
	if resolved == "" {
		tid := safeURLSegment(strings.TrimSpace(ecm.GetTargetID()), false)
		uname := safeURLSegment(strings.TrimSpace(ecm.GetTargetUsername()), false)
		switch {
		case isArmadilloFacebookTarget(tt) && tid != "":
			switch tt {
			case waArmadilloXMA.ExtendedContentMessage_FB_SHORT:
				resolved = "https://www.facebook.com/reel/" + tid
			case waArmadilloXMA.ExtendedContentMessage_FB_EVENT:
				resolved = "https://www.facebook.com/events/" + tid
			case waArmadilloXMA.ExtendedContentMessage_FB_FEED_VIDEO_SHARE:
				resolved = "https://www.facebook.com/watch/?v=" + tid
			default:
				resolved = "https://www.facebook.com/" + tid
			}
		case isArmadilloFacebookTarget(tt) && uname != "":
			resolved = "https://www.facebook.com/" + uname
		case isArmadilloInstagramTarget(tt) && uname != "":
			resolved = "https://www.instagram.com/" + uname + "/"
		}
		if resolved != "" {
			resolved = cleanShareURL(resolved)
		}
	}

	previews := decodeArmadilloPreviewMedia(ecm)
	mediaIdx := -1
	if len(previews) > 0 {
		att = append(att, previews...)
		mediaIdx = len(att) - 1
	}

	author := strings.TrimSpace(firstNonEmpty(ecm.GetHeaderTitle(), ecm.GetTargetUsername(), ecm.GetHeaderSubtitle()))
	title := strings.TrimSpace(firstNonEmpty(ecm.GetTitleText(), ecm.GetOverlayTitle(), bloksTitle))
	subtitle := dedupeSubtitle(author, title, firstNonEmpty(ecm.GetSubtitleText(), ecm.GetOverlayDescription(), bloksSub))
	source := strings.TrimSpace(firstNonEmpty(hostLabel(resolved), defaultSourceForTarget(tt)))
	kind := armadilloTargetKind(tt, resolved)

	if resolved == "" && title == "" && subtitle == "" && author == "" && mediaIdx < 0 {
		if body != "" {
			return body, body, att, nil
		}
		return "[shared link or post]", "", att, nil
	}
	links = []LinkPreview{{
		URL:        resolved,
		Title:      title,
		Subtitle:   subtitle,
		Author:     author,
		Source:     source,
		Kind:       kind,
		MediaIndex: mediaIdx,
	}}
	return formatLinksSummary(body, links), body, att, links
}

func consumerExtendedTextPreview(v *waConsumerApplication.ConsumerApplication_ExtendedTextMessage, att *[]Media) []LinkPreview {
	if v == nil {
		return nil
	}
	u := firstNonEmpty(cleanShareURL(v.GetCanonicalURL()), cleanShareURL(v.GetMatchedText()))
	title := strings.TrimSpace(v.GetTitle())
	desc := strings.TrimSpace(v.GetDescription())
	mediaIdx := -1
	if t, err := v.DecodeThumbnail(); err == nil && t.GetIntegral().GetTransport().GetIntegral().GetDirectPath() != "" {
		m := waMediaFromTransport(MediaImage, t.GetIntegral().GetTransport(), whatsmeow.MediaImage)
		m.Width = int(t.GetAncillary().GetWidth())
		m.Height = int(t.GetAncillary().GetHeight())
		*att = append(*att, m)
		mediaIdx = len(*att) - 1
	}
	if u == "" || (title == "" && desc == "" && mediaIdx < 0) {
		return nil
	}
	return []LinkPreview{{
		URL:        u,
		Title:      title,
		Subtitle:   dedupeSubtitle("", title, desc),
		Source:     hostLabel(u),
		Kind:       inferLinkKind(u),
		MediaIndex: mediaIdx,
	}}
}
