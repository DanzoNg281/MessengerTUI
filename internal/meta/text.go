package meta

import (
	"strings"

	"go.mau.fi/whatsmeow/proto/waArmadilloApplication"
	"go.mau.fi/whatsmeow/proto/waCommon"
	"go.mau.fi/whatsmeow/proto/waConsumerApplication"
)

// fbMessageContent returns display text, the user's own text (no
// placeholders) and any attachments of a decrypted message.
func fbMessageContent(msg any) (text, body string, att []Media) {
	text, body, att, _ = fbMessageContentWithLinks(msg)
	return
}

// fbMessageContentWithLinks returns display text, the user's own text (no
// placeholders), any attachments, and any link/post previews of a decrypted message.
func fbMessageContentWithLinks(msg any) (text, body string, att []Media, links []LinkPreview) {
	text, body, att, links, _ = fbMessageContentFull(msg)
	return
}

// fbMessageContentFull also returns any Armadillo reply override key.
func fbMessageContentFull(msg any) (text, body string, att []Media, links []LinkPreview, replyOverride *waCommon.MessageKey) {
	if ca, ok := msg.(*waConsumerApplication.ConsumerApplication); ok {
		p := ca.GetPayload()
		if p.GetApplicationData().GetRevoke() != nil {
			return "[message unsent]", "[message unsent]", nil, nil, nil
		}
		c := p.GetContent()
		text = consumerText(c)
		att = consumerMedia(c)
		switch v := c.GetContent().(type) {
		case *waConsumerApplication.ConsumerApplication_Content_MessageText:
			body = v.MessageText.GetText()
		case *waConsumerApplication.ConsumerApplication_Content_ExtendedTextMessage:
			body = v.ExtendedTextMessage.GetText().GetText()
			links = consumerExtendedTextPreview(v.ExtendedTextMessage, &att)
		case *waConsumerApplication.ConsumerApplication_Content_ImageMessage:
			body = v.ImageMessage.GetCaption().GetText()
		case *waConsumerApplication.ConsumerApplication_Content_VideoMessage:
			body = v.VideoMessage.GetCaption().GetText()
		default:
			if len(att) == 0 {
				body = text
			}
		}
		return
	}
	if arm, ok := msg.(*waArmadilloApplication.Armadillo); ok {
		c := arm.GetPayload().GetContent()
		if c == nil {
			return "", "", nil, nil, nil
		}
		if ext, ok := c.GetContent().(*waArmadilloApplication.Armadillo_Content_ExtendedContentMessage); ok {
			text, body, att, links = armadilloExtendedContent(ext.ExtendedContentMessage)
			return
		}
		if bump, ok := c.GetContent().(*waArmadilloApplication.Armadillo_Content_BumpExistingMessage_); ok {
			replyOverride = bump.BumpExistingMessage.GetKey()
		}
		text = armadilloText(c)
		return text, text, nil, nil, replyOverride
	}
	return "", "", nil, nil, nil
}

// fbMessageText turns a decrypted Messenger message into display text. It
// returns "" for payloads that aren't user-visible content.
func fbMessageText(msg any) string {
	switch m := msg.(type) {
	case *waConsumerApplication.ConsumerApplication:
		p := m.GetPayload()
		if p.GetApplicationData().GetRevoke() != nil {
			return "[message unsent]"
		}
		return consumerText(p.GetContent())
	case *waArmadilloApplication.Armadillo:
		if m.GetPayload().GetContent() == nil {
			return ""
		}
		return armadilloText(m.GetPayload().GetContent())
	}
	return ""
}

func withCaption(label, caption string) string {
	return strings.TrimSpace(label + " " + caption)
}

func consumerText(c *waConsumerApplication.ConsumerApplication_Content) string {
	if c == nil {
		return ""
	}
	switch v := c.GetContent().(type) {
	case *waConsumerApplication.ConsumerApplication_Content_MessageText:
		return v.MessageText.GetText()
	case *waConsumerApplication.ConsumerApplication_Content_ExtendedTextMessage:
		return v.ExtendedTextMessage.GetText().GetText()
	case *waConsumerApplication.ConsumerApplication_Content_ImageMessage:
		return withCaption("[photo]", v.ImageMessage.GetCaption().GetText())
	case *waConsumerApplication.ConsumerApplication_Content_VideoMessage:
		label := "[video]"
		if t, err := v.VideoMessage.Decode(); err == nil &&
			(t.GetAncillary().GetGifPlayback() || t.GetIntegral().GetTransport().GetAncillary().GetMimetype() == "image/gif") {
			label = "[GIF]"
		}
		return withCaption(label, v.VideoMessage.GetCaption().GetText())
	case *waConsumerApplication.ConsumerApplication_Content_AudioMessage:
		return "[voice message]"
	case *waConsumerApplication.ConsumerApplication_Content_DocumentMessage:
		return withCaption("[file]", v.DocumentMessage.GetFileName())
	case *waConsumerApplication.ConsumerApplication_Content_StickerMessage:
		return "[sticker]"
	case *waConsumerApplication.ConsumerApplication_Content_ViewOnceMessage:
		return "[view-once media]"
	case *waConsumerApplication.ConsumerApplication_Content_LocationMessage,
		*waConsumerApplication.ConsumerApplication_Content_LiveLocationMessage:
		return "[location]"
	case *waConsumerApplication.ConsumerApplication_Content_ContactMessage,
		*waConsumerApplication.ConsumerApplication_Content_ContactsArrayMessage:
		return "[contact]"
	case *waConsumerApplication.ConsumerApplication_Content_ReactionMessage:
		return "" // handled as ReactionEvent
	case *waConsumerApplication.ConsumerApplication_Content_EditMessage:
		return "[edited] " + v.EditMessage.GetMessage().GetText()
	case *waConsumerApplication.ConsumerApplication_Content_PollCreationMessage:
		return "[poll]"
	case *waConsumerApplication.ConsumerApplication_Content_PollUpdateMessage:
		return ""
	}
	return "[unsupported message]"
}

func armadilloText(c *waArmadilloApplication.Armadillo_Content) string {
	switch c.GetContent().(type) {
	case *waArmadilloApplication.Armadillo_Content_CommonSticker_:
		return "👍"
	case *waArmadilloApplication.Armadillo_Content_RavenMessage_, *waArmadilloApplication.Armadillo_Content_RavenMessageMsgr:
		return "[view-once media]"
	case *waArmadilloApplication.Armadillo_Content_ImageGalleryMessage_:
		return "[photos]"
	case *waArmadilloApplication.Armadillo_Content_ExtendedContentMessage:
		return "[shared link or post]"
	case *waArmadilloApplication.Armadillo_Content_BumpExistingMessage_:
		return "[bumped a message]"
	case *waArmadilloApplication.Armadillo_Content_RavenActionNotifMessage_:
		return ""
	}
	return "[unsupported message]"
}
