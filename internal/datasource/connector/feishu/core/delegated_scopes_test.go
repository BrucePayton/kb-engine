package core

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestDelegatedOAuthScopesForDataSourceExcludeContactScopes(t *testing.T) {
	scopes, err := DelegatedOAuthScopesForPurpose(DelegatedAuthorizationPurposeDataSource)
	require.NoError(t, err)
	require.Contains(t, strings.Fields(scopes), "wiki:wiki:readonly")
	require.Contains(t, strings.Fields(scopes), "offline_access")
	require.NotContains(t, strings.Fields(scopes), "contact:user.department:readonly")
	require.NotContains(t, strings.Fields(scopes), "contact:department.organize:readonly")
}

func TestDelegatedOAuthScopesForIMACLIncludeDepartmentScopes(t *testing.T) {
	scopes, err := DelegatedOAuthScopesForPurpose(DelegatedAuthorizationPurposeIMACL)
	require.NoError(t, err)
	require.Contains(t, strings.Fields(scopes), "wiki:wiki:readonly")
	require.Contains(t, strings.Fields(scopes), "contact:user.department:readonly")
	require.Contains(t, strings.Fields(scopes), "contact:department.base:readonly")
	require.Contains(t, strings.Fields(scopes), "contact:department.organize:readonly")
}

func TestDelegatedOAuthScopesForPurposeDefaultsToDataSourceAndRejectsUnknown(t *testing.T) {
	defaultScopes, err := DelegatedOAuthScopesForPurpose("")
	require.NoError(t, err)
	require.Equal(t, DelegatedOAuthScopes, defaultScopes)

	_, err = DelegatedOAuthScopesForPurpose("unknown")
	require.ErrorContains(t, err, "unsupported Feishu delegated authorization purpose")
}
