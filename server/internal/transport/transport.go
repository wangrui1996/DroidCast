package transport

import (
	"context"
	"encoding/binary"
	"errors"
	"net/http"
	"time"
)

const (
	videoPacketHeaderSize = 20
	videoPacketVersion    = 1
	videoCodecH264        = 1
	videoFlagKeyFrame     = 1
)

type VideoPacket struct {
	Data     []byte
	PTS      time.Duration
	KeyFrame bool
	Config   bool // Scrcpy codec configuration packet (internal only)
	Codec    string
}

type AudioPacket struct {
	Data       []byte
	PTS        time.Duration
	Codec      string
	SampleRate uint32
	Channels   uint32
}

type ControlEvent struct {
	Type      string  `json:"type"`
	X         float64 `json:"x,omitempty"`
	Y         float64 `json:"y,omitempty"`
	PointerID int     `json:"pointerId,omitempty"`
	Action    string  `json:"action,omitempty"`
	Text      string  `json:"text,omitempty"`
	KeyCode   int     `json:"keyCode,omitempty"`
}

type ControlHandler func(context.Context, ControlEvent) error

// Unlock owns a bounded asynchronous job tied to the control channel.
// All other events must finish within the normal two-second write budget.
func (h ControlHandler) Dispatch(channel context.Context, event ControlEvent) error {
	if event.Type == "system" && event.Action == "unlock" {
		return h(channel, event)
	}
	ctx, cancel := context.WithTimeout(channel, 2*time.Second)
	defer cancel()
	return h(ctx, event)
}

type Server interface {
	Mount(*http.ServeMux)
	PublishVideo(context.Context, VideoPacket) error
	PublishAudio(context.Context, AudioPacket) error
	Close() error
	ViewerCount() int
	ResetVideoCache()
	DropSubscribers()
	WaitVideoReady(context.Context) error
}

// MarshalVideoPacket defines the binary WebSocket envelope used by the browser.
// Layout: magic[4], version[1], codec[1], flags[1], reserved[1],
// pts_us[8], payload_length[4], payload[n]. All integers are big-endian.
func MarshalVideoPacket(packet VideoPacket) ([]byte, error) {
	if packet.Codec != "" && packet.Codec != "h264" {
		return nil, errors.New("unsupported video codec")
	}
	if len(packet.Data) == 0 {
		return nil, errors.New("empty video payload")
	}
	if uint64(len(packet.Data)) > uint64(^uint32(0)) {
		return nil, errors.New("video payload is too large")
	}

	result := make([]byte, videoPacketHeaderSize+len(packet.Data))
	copy(result[0:4], "RCV1")
	result[4] = videoPacketVersion
	result[5] = videoCodecH264
	if packet.KeyFrame {
		result[6] = videoFlagKeyFrame
	}

	ptsMicros := packet.PTS.Microseconds()
	if ptsMicros < 0 {
		ptsMicros = 0
	}
	binary.BigEndian.PutUint64(result[8:16], uint64(ptsMicros))
	binary.BigEndian.PutUint32(result[16:20], uint32(len(packet.Data)))
	copy(result[videoPacketHeaderSize:], packet.Data)
	return result, nil
}
