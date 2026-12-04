package meta

import (
	"strings"

	"go.mau.fi/whatsmeow/proto/waArmadilloApplication"
	"go.mau.fi/whatsmeow/proto/waConsumerApplication"
)

// fbMessageContent returns display text, the user's own text (no
// placeholders) and any attachments of a decrypted message.
func fbMessageContent(msg any) (text, body string, att []Media) {
	text = fbMessageText(msg)
	if ca, ok := msg.(*waConsumerApplication.ConsumerApplication); ok {
		c := ca.GetPayload().GetContent()
		att = consumerMedia(c)
		switch v := c.GetContent().(type) {
		case *waConsumerApplication.ConsumerApplication_Content_MessageText:
			body = v.MessageText.GetText()
		case *waConsumerApplication.ConsumerApplication_Content_ExtendedTextMessage:
			body = v.ExtendedTextMessage.GetText().GetText()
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
	return text, text, nil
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
		if v.ReactionMessage.GetText() == "" {
			return "" // reaction removed
		}
		return "[reacted " + v.ReactionMessage.GetText() + "]"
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
