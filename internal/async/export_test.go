package async

import (
	"github.com/hibiken/asynq"
	"github.com/openkcm/common-sdk/pkg/jwtsigning"
	"github.com/redis/go-redis/v9"
)

func (a *App) GetRedisClient() redis.UniversalClient {
	return a.redisClient
}

func (a *App) GetFanOutOpts(taskType string) (bool, []asynq.Option) {
	return a.getFanOutOpts(taskType)
}

var BuildRedisConnOpt = buildRedisConnOpt

func NewSigningClient(signer *jwtsigning.Signer) Client {
	return (&App{signer: signer}).Client()
}
