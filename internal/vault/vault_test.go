package vault

import (
	"bytes"
	"encoding/base64"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestSealedOpensOnlyWithItsKeyAndContext(t *testing.T) {
	key := bytes.Repeat([]byte{7}, 32)
	v, err := Parse(base64.StdEncoding.EncodeToString(key))
	require.NoError(t, err)

	plain := []byte(`{"text":"Jean 3:16"}`)
	sealed := v.Seal(plain, []byte("1/bible_notes/JHN.3.16"))
	require.NotContains(t, string(sealed), "Jean")
	// a new nonce each time
	require.NotEqual(t, sealed, v.Seal(plain, []byte("1/bible_notes/JHN.3.16")))

	opened, err := v.Open(sealed, []byte("1/bible_notes/JHN.3.16"))
	require.NoError(t, err)
	require.Equal(t, plain, opened)

	// another item's, another member's
	_, err = v.Open(sealed, []byte("2/bible_notes/JHN.3.16"))
	require.ErrorIs(t, err, ErrUnreadable)
	// another key
	other, err := New(bytes.Repeat([]byte{8}, 32))
	require.NoError(t, err)
	_, err = other.Open(sealed, []byte("1/bible_notes/JHN.3.16"))
	require.ErrorIs(t, err, ErrUnreadable)
	// changed, cut
	sealed[len(sealed)-1] ^= 1
	_, err = v.Open(sealed, []byte("1/bible_notes/JHN.3.16"))
	require.ErrorIs(t, err, ErrUnreadable)
	_, err = v.Open(sealed[:5], nil)
	require.ErrorIs(t, err, ErrUnreadable)
}

func TestTheKeyMustBe32BytesOfBase64(t *testing.T) {
	_, err := Parse("not base64!")
	require.Error(t, err)
	_, err = Parse(base64.StdEncoding.EncodeToString([]byte("short")))
	require.Error(t, err)
}

func TestAPreviousKeyStillOpensWhatItSealed(t *testing.T) {
	oldKey := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{7}, 32))
	newKey := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{9}, 32))
	before, err := Parse(oldKey)
	require.NoError(t, err)
	sealedBefore := before.Seal([]byte("avant"), []byte("1/fasts/a"))

	after, err := Parse(newKey)
	require.NoError(t, err)
	_, err = after.Open(sealedBefore, []byte("1/fasts/a"))
	require.ErrorIs(t, err, ErrUnreadable)

	rotated, err := after.WithPrevious(oldKey)
	require.NoError(t, err)
	opened, err := rotated.Open(sealedBefore, []byte("1/fasts/a"))
	require.NoError(t, err)
	require.Equal(t, []byte("avant"), opened)

	// what is sealed now is the new key's only
	sealedAfter := rotated.Seal([]byte("après"), []byte("1/fasts/a"))
	_, err = before.Open(sealedAfter, []byte("1/fasts/a"))
	require.ErrorIs(t, err, ErrUnreadable)
	opened, err = after.Open(sealedAfter, []byte("1/fasts/a"))
	require.NoError(t, err)
	require.Equal(t, []byte("après"), opened)
	// still bound to its item
	_, err = rotated.Open(sealedBefore, []byte("2/fasts/a"))
	require.ErrorIs(t, err, ErrUnreadable)

	_, err = after.WithPrevious("not base64!")
	require.Error(t, err)
}
