package node

import (
	"context"
	"errors"
	"os"
	"ppeelink/utils"
	"strings"
)

// SubscriptionTemplate returns the exact bytes the encoder will consume.
// Remote inputs use the shared bounded GET path; local templates must be regular files.
func SubscriptionTemplate(ctx context.Context, scope, file string) ([]byte, error) {
	if strings.Contains(file, "://") {
		if scope != "" {
			scope = "template:" + scope
		}
		return utils.FetchSubscriptionSource(ctx, scope, file)
	}
	info, err := os.Stat(file)
	if err != nil || !info.Mode().IsRegular() || info.Size() > utils.SubscriptionSourceLimit {
		return nil, errors.New("本地订阅模板不可读")
	}
	f, err := os.Open(file)
	if err != nil {
		return nil, errors.New("本地订阅模板不可读")
	}
	defer f.Close()
	return utils.ReadSubscriptionBytes(f)
}
func templateData(file string, prepared []byte) ([]byte, error) {
	if prepared != nil {
		return prepared, nil
	}
	return SubscriptionTemplate(context.Background(), "", file)
}
