package hostbridge

import (
	"context"
	"encoding/json"
	"errors"
	"sync"

	"freetier2api-plugin/cpasdk/pluginabi"
)

type httpOperation struct {
	ID string `json:"operation_id"`
}

func openHTTPOperation(ctx context.Context) (httpOperation, func(), error) {
	var operation httpOperation
	raw, err := CallCtx(ctx, pluginabi.MethodHostHTTPOperationOpen, struct{}{})
	if err != nil {
		return operation, nil, err
	}
	if json.Unmarshal(raw, &operation) != nil || operation.ID == "" {
		return operation, nil, errors.New("host HTTP operation unavailable")
	}
	callbackID := CallbackID(ctx)
	finish := sync.OnceFunc(func() {
		// 控制回调不能等普通出站槽位，否则满载时无法取消正在占用槽位的请求。
		// 每个已打开的操作只发一次，仍纳入卸载排空。
		if beginWork() {
			defer inflightWG.Done()
			if impl, err := current(); err == nil {
				_, _ = impl(callbackID, pluginabi.MethodHostHTTPCancel, operation)
			}
		}
	})
	stop := context.AfterFunc(ctx, finish)
	return operation, func() {
		stop()
		finish()
	}, nil
}
