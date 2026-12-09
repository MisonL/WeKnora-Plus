package mail

import (
	"encoding/json"
	"errors"
	"strings"

	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/Tencent/WeKnora/internal/utils"
)

// mailSealEnvelope is the authenticated content of a sealed mail task.
// Binding the recipient and template INSIDE the ciphertext means a party
// who can write to the queue cannot redirect a sealed message: the worker
// compares these values with the outer task fields after decryption.
type mailSealEnvelope struct {
	To       string            `json:"to"`
	Template string            `json:"template"`
	Vars     map[string]string `json:"vars"`
	// Legacy marks a payload produced by the first (pre-binding) sealed
	// format, which stored the bare Vars object. Such payloads carry no
	// authenticated To/Template; they are accepted only so a rolling
	// upgrade does not archive messages that were already queued.
	Legacy bool `json:"-"`
}

// sealMailEnvelope encrypts the mail request before it enters the task
// queue. Reset mails embed bearer links, and asynq keeps the task payload
// in Redis (plus RDB snapshots and inspector views), so the queue must
// carry ciphertext rather than a live credential.
func sealMailEnvelope(msg interfaces.MailMessage) (string, error) {
	key := utils.TaskPayloadSealKey()
	if key == nil {
		return "", errors.New("no task-payload seal key: set SYSTEM_AES_KEY or JWT_SECRET")
	}
	raw, err := json.Marshal(mailSealEnvelope{
		To:       msg.To,
		Template: msg.Template,
		Vars:     msg.Vars,
	})
	if err != nil {
		return "", err
	}
	return utils.EncryptAESGCM(string(raw), key)
}

// unsealMailEnvelope reverses sealMailEnvelope inside the worker. It is
// deliberately strict: a value without the enc:v1: prefix is rejected
// instead of being treated as legacy plaintext.
func unsealMailEnvelope(sealed string) (*mailSealEnvelope, error) {
	if !strings.HasPrefix(sealed, utils.EncPrefix) {
		return nil, errors.New("sealed mail task is missing the enc:v1: envelope")
	}
	key := utils.TaskPayloadSealKey()
	if key == nil {
		return nil, errors.New("cannot unseal mail task: no task-payload seal key")
	}
	plain, err := utils.DecryptAESGCM(sealed, key)
	if err != nil {
		return nil, err
	}
	var env mailSealEnvelope
	if err := json.Unmarshal([]byte(plain), &env); err == nil &&
		(env.To != "" || env.Template != "" || env.Vars != nil) {
		return &env, nil
	}
	// First-generation sealed payloads stored the flat Vars object. Accept
	// them so a rolling upgrade does not archive already-queued mail; they
	// predate recipient/template binding, and new payloads never use this
	// shape.
	var flat map[string]string
	if err := json.Unmarshal([]byte(plain), &flat); err != nil {
		return nil, errors.New("sealed mail task has an unrecognized format")
	}
	return &mailSealEnvelope{Vars: flat, Legacy: true}, nil
}
