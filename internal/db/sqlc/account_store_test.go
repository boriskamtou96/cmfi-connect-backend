package db

import (
	"context"
	"database/sql"
	"strings"
	"testing"

	"github.com/go-faker/faker/v4"
	"github.com/stretchr/testify/require"
)

func TestRegisterUserTxLeavesNoAccountWithoutItsProfile(t *testing.T) {
	ctx := context.Background()
	user := RegisterUserParams{
		FirstName:    faker.FirstName(),
		PhoneNumber:  sql.NullString{String: faker.E164PhoneNumber(), Valid: true},
		HashPassword: []byte(faker.Password()),
		Username:     "member" + strings.ToLower(faker.Username()),
	}

	// a profile the database refuses (a last name past 255 characters)
	_, err := testStore().RegisterUserTx(ctx, user, CreateProfileParams{
		FirstName: user.FirstName,
		LastName:  sql.NullString{String: strings.Repeat("x", 300), Valid: true},
	})
	require.Error(t, err)
	_, err = testQueries.GetUserByUsername(ctx, user.Username)
	require.ErrorIs(t, err, sql.ErrNoRows)

	// a good one: both are there
	created, err := testStore().RegisterUserTx(ctx, user, CreateProfileParams{FirstName: user.FirstName})
	require.NoError(t, err)
	t.Cleanup(func() { _ = testQueries.DeleteUser(ctx, created.ID) })
	profile, err := testQueries.GetProfile(ctx, created.ID)
	require.NoError(t, err)
	require.Equal(t, user.FirstName, profile.FirstName)
}
