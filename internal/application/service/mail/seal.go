package mail

import (
	"encoding/json"
	"errors"
	"fmt"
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

// errMailEnvelopeShape marks a payload whose shape can never be accepted,
// no matter how often the task is retried: a value without the enc:v1:
// prefix, a ciphertext that does not decrypt to an envelope, or one missing
// its binding fields. The handler turns it into asynq.SkipRetry so the task
// is archived immediately instead of burning the retry budget. Decryption
// and key errors are deliberately NOT shape errors — a rotated or missing
// key can be repaired within the retry window.
var errMailEnvelopeShape = errors.New("sealed mail task is not a recognized envelope")

// unsealMailEnvelope reverses sealMailEnvelope inside the worker. It is
// deliberately strict: a value without the enc:v1: prefix is rejected
// instead of being treated as legacy plaintext. There is deliberately no
// compatibility path for any other payload shape either — the unbound
// flat-Vars format existed only on the review branch and never shipped, so
// no queued payload in any deployment predates the envelope. A stale-shape
// payload is rejected and archived for an operator to resend; accepting it
// would restore a redirect hole for old ciphertext that outlives the
// upgrade.
func unsealMailEnvelope(sealed string) (*mailSealEnvelope, error) {
	if !strings.HasPrefix(sealed, utils.EncPrefix) {
		return nil, fmt.Errorf("%w: missing the enc:v1: prefix", errMailEnvelopeShape)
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
	if err := json.Unmarshal([]byte(plain), &env); err != nil {
		return nil, fmt.Errorf("%w: %v", errMailEnvelopeShape, err)
	}
	if env.To == "" || env.Template == "" {
		return nil, errMailEnvelopeShape
	}
	return &env, nil
}
