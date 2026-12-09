package mail

import (
	"encoding/json"
	"errors"

	"github.com/Tencent/WeKnora/internal/utils"
)

// sealMailVars encrypts the template variables before they enter the task
// queue. Reset and invitation mails embed bearer links, and asynq keeps the
// task payload in Redis (plus RDB snapshots and inspector views), so the
// queue must carry ciphertext rather than a live credential.
func sealMailVars(vars map[string]string) (string, error) {
	key := utils.TaskPayloadSealKey()
	if key == nil {
		return "", errors.New("no task-payload seal key: set SYSTEM_AES_KEY or JWT_SECRET")
	}
	raw, err := json.Marshal(vars)
	if err != nil {
		return "", err
	}
	return utils.EncryptAESGCM(string(raw), key)
}

// unsealMailVars reverses sealMailVars inside the worker.
func unsealMailVars(sealed string) (map[string]string, error) {
	key := utils.TaskPayloadSealKey()
	if key == nil {
		return nil, errors.New("cannot unseal mail task: no task-payload seal key")
	}
	plain, err := utils.DecryptAESGCM(sealed, key)
	if err != nil {
		return nil, err
	}
	var vars map[string]string
	if err := json.Unmarshal([]byte(plain), &vars); err != nil {
		return nil, err
	}
	return vars, nil
}
