// Package proto defines the limited signaling envelope. No game data flows here.
package proto

type Message struct {
	Type    string `json:"type"`
	Invite  string `json:"invite,omitempty"`
	Peer    string `json:"peer,omitempty"`
	SDP     string `json:"sdp,omitempty"`
	Code    string `json:"code,omitempty"`
	Message string `json:"message,omitempty"`
}
