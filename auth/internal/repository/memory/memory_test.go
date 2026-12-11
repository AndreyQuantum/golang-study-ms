package memory

import (
	"testing"

	"github.com/AndreyQuantum/golang-study-ms/auth/internal/domain"
	"github.com/AndreyQuantum/golang-study-ms/auth/internal/repository/repotest"
)

func TestUserRepository(t *testing.T) {
	repotest.RunUserSuite(t, func(t *testing.T) domain.UserRepository { return New() })
}
