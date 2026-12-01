//go:build unit

package admin

import (
	"context"
	"sync"

	"github.com/gin-gonic/gin"

	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
)

const testResetAdminPassword = "correct-horse"

var (
	testResetAdminHashOnce sync.Once
	testResetAdminHash     string
)

// resetPasswordVerifierStub returns an admin whose password is testResetAdminPassword.
type resetPasswordVerifierStub struct {
	err   error
	calls int
}

func (s *resetPasswordVerifierStub) GetByID(_ context.Context, id int64) (*service.User, error) {
	s.calls++
	if s.err != nil {
		return nil, s.err
	}
	testResetAdminHashOnce.Do(func() {
		u := &service.User{}
		_ = u.SetPassword(testResetAdminPassword)
		testResetAdminHash = u.PasswordHash
	})
	return &service.User{ID: id, Role: service.RoleAdmin, Status: service.StatusActive, PasswordHash: testResetAdminHash}, nil
}

// withResetAdminSubject marks the request as coming from an authenticated admin.
func withResetAdminSubject(c *gin.Context) {
	c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: 1})
}
