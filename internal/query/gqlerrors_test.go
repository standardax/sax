package query

import "testing"

// ClassifyGraphQLResponse on real-shaped bodies: Linear's, Twenty's and Saleor's as they answered,
// the frameworks' conventions, and bodies that aren't GraphQL errors at all.
func TestClassifyGraphQLResponse(t *testing.T) {
	for _, c := range []struct {
		name, body, kind, code string
	}{
		// Linear answers a missing or bad key 401, with the code and status in extensions.
		{"linear 401", `{"errors":[{"message":"Authentication required, not authenticated","extensions":{"type":"authentication error","code":"AUTHENTICATION_ERROR","statusCode":401,"userError":true,"userPresentableMessage":"You need to authenticate to access this operation.","meta":{},"http":{"status":401}}}]}`, GraphQLAuth, "AUTHENTICATION_ERROR"},
		// Linear's 200 for an entity that isn't there: a failure, not about auth.
		{"linear 200 input error", `{"errors":[{"message":"Entity not found: Issue","path":["issue"],"locations":[{"line":1,"column":17}],"extensions":{"type":"invalid input","code":"INPUT_ERROR","statusCode":400,"userError":true,"userPresentableMessage":"Could not find referenced Issue."}}],"data":null}`, GraphQLFailed, "INPUT_ERROR"},
		{"linear validation", `{"errors":[{"message":"Cannot query field \"nosuchfield\" on type \"User\".","extensions":{"http":{"status":400,"headers":{}},"code":"GRAPHQL_VALIDATION_FAILED","type":"graphql error","userError":true}}]}`, GraphQLFailed, "GRAPHQL_VALIDATION_FAILED"},
		// Twenty answers a missing or bad key 200, with no data key.
		{"twenty 200", `{"errors":[{"message":"Authentication required","extensions":{"subCode":"UNAUTHENTICATED","userFriendlyMessage":{"id":"z+7x/s","message":"You must be authenticated to perform this action."},"code":"UNAUTHENTICATED"}}]}`, GraphQLAuth, "UNAUTHENTICATED"},
		// Saleor: a staff-only query leaves its nullable root field null.
		{"saleor staff only", `{"errors":[{"message":"To access this path, you need one of the following permissions: MANAGE_STAFF","locations":[{"line":1,"column":3}],"path":["staffUsers"],"extensions":{"exception":{"code":"PermissionDenied"}}}],"data":{"staffUsers":null},"extensions":{"cost":{"requestedQueryCost":1,"maximumAvailable":50000}}}`, GraphQLAuth, "PermissionDenied"},
		{"saleor partial", `{"errors":[{"message":"To access this path, you need one of the following permissions: MANAGE_STAFF","path":["staffUsers"],"extensions":{"exception":{"code":"PermissionDenied"}}}],"data":{"shop":{"name":"Saleor e-commerce"},"staffUsers":null}}`, GraphQLPartial, "PermissionDenied"},
		{"saleor generic", `{"errors":[{"message":"Must provide a query string.","extensions":{"exception":{"code":"GraphQLError"}}}]}`, GraphQLFailed, "GraphQLError"},
		{"apollo forbidden", `{"errors":[{"message":"no","extensions":{"code":"FORBIDDEN"}}],"data":null}`, GraphQLAuth, "FORBIDDEN"},
		{"dgs permission denied", `{"errors":[{"message":"denied","extensions":{"errorType":"PERMISSION_DENIED"}}],"data":null}`, GraphQLAuth, "PERMISSION_DENIED"},
		{"spring unauthorized", `{"errors":[{"message":"Unauthorized","extensions":{"classification":"UNAUTHORIZED"}}],"data":null}`, GraphQLAuth, "UNAUTHORIZED"},
		{"spring classification object", `{"errors":[{"message":"x","extensions":{"classification":{"type":"FORBIDDEN"}}}]}`, GraphQLAuth, "FORBIDDEN"},
		{"appsync", `{"errors":[{"errorType":"UnauthorizedException","message":"Not Authorized to access listTodos on type Query"}],"data":null}`, GraphQLAuth, "UnauthorizedException"},
		{"github type", `{"errors":[{"type":"INSUFFICIENT_SCOPES","message":"Your token has not been granted the required scopes"}]}`, GraphQLAuth, "INSUFFICIENT_SCOPES"},
		{"hasura access denied", `{"errors":[{"extensions":{"path":"$","code":"access-denied"},"message":"x-hasura-admin-secret/x-hasura-access-key required, but not found"}]}`, GraphQLAuth, "access-denied"},
		{"hasura invalid jwt", `{"errors":[{"extensions":{"path":"$","code":"invalid-jwt"},"message":"Could not verify JWT: JWSError JWSInvalidSignature"}]}`, GraphQLAuth, "invalid-jwt"},
		{"hotchocolate not authenticated", `{"errors":[{"message":"The current user is not authorized to access this resource.","extensions":{"code":"AUTH_NOT_AUTHENTICATED"}}],"data":null}`, GraphQLAuth, "AUTH_NOT_AUTHENTICATED"},
		{"hotchocolate not authorized", `{"errors":[{"message":"x","extensions":{"code":"AUTH_NOT_AUTHORIZED"}}],"data":null}`, GraphQLAuth, "AUTH_NOT_AUTHORIZED"},
		// The status the error says it meant, with no auth code.
		{"status only", `{"errors":[{"message":"Something went wrong","extensions":{"http":{"status":401}}}]}`, GraphQLAuth, "status 401"},
		{"statusCode 403", `{"errors":[{"message":"Nope","extensions":{"statusCode":403}}]}`, GraphQLAuth, "status 403"},
		// The message decides only when there's no code, or only a catch-all one.
		{"message only", `{"errors":[{"message":"Not authenticated"}],"data":null}`, GraphQLAuth, "message"},
		{"message you must be", `{"errors":[{"message":"You must be logged in to do this"}]}`, GraphQLAuth, "message"},
		{"message missing key", `{"errors":[{"message":"Missing API key"}]}`, GraphQLAuth, "message"},
		{"catch-all java", `{"errors":[{"message":"Access denied","extensions":{"classification":"DataFetchingException"}}],"data":null}`, GraphQLAuth, "message"},
		// django-graphql-jwt's and DRF's own wording.
		{"catch-all graphene", `{"errors":[{"message":"You do not have permission to perform this action","extensions":{"exception":{"code":"GraphQLError"}}}]}`, GraphQLAuth, "message"},
		{"drf credentials", `{"errors":[{"message":"Authentication credentials were not provided."}],"data":null}`, GraphQLAuth, "message"},
		{"catch-all graphene other", `{"errors":[{"message":"Order not found","extensions":{"exception":{"code":"GraphQLError"}}}]}`, GraphQLFailed, "GraphQLError"},
		// A login mutation's answers and pagination tokens aren't the API refusing the key.
		{"login invalid credentials", `{"errors":[{"message":"Invalid credentials"}],"data":{"login":null}}`, GraphQLFailed, ""},
		{"login code", `{"errors":[{"message":"Wrong password","extensions":{"code":"INVALID_CREDENTIALS"}}],"data":null}`, GraphQLFailed, "INVALID_CREDENTIALS"},
		{"pagination token", `{"errors":[{"message":"Invalid token","extensions":{"code":"INVALID_TOKEN"}}],"data":null}`, GraphQLFailed, "INVALID_TOKEN"},
		{"reset token expired", `{"errors":[{"message":"Token has expired"}],"data":null}`, GraphQLFailed, ""},
		// A partial answer carrying an auth error keeps its code.
		{"partial with auth", `{"errors":[{"message":"x","extensions":{"code":"INPUT_ERROR"}},{"message":"y","extensions":{"code":"UNAUTHENTICATED"}}],"data":{"public":{"id":"1"},"me":null}}`, GraphQLPartial, "UNAUTHENTICATED"},
		// A code is cleaned for reports: control characters dropped, 64 bytes at most.
		{"long code", `{"errors":[{"extensions":{"code":"A\u0007BCDEFGHIJKLMNOPQRSTUVWXYZABCDEFGHIJKLMNOPQRSTUVWXYZABCDEFGHIJKLMNOPQRSTUVWXYZ"}}],"data":null}`, GraphQLFailed, "ABCDEFGHIJKLMNOPQRSTUVWXYZABCDEFGHIJKLMNOPQRSTUVWXYZABCDEFGHIJKL"},
		{"catch-all graphene auth", `{"errors":[{"message":"Permission denied","extensions":{"exception":{"code":"GraphQLError"}}}]}`, GraphQLAuth, "message"},
		{"message other", `{"errors":[{"message":"Something failed"}],"data":null}`, GraphQLFailed, ""},
		// A specific non-auth code isn't overruled by its message.
		{"specific code wins", `{"errors":[{"message":"Unauthorized value for field","extensions":{"code":"BAD_USER_INPUT"}}],"data":null}`, GraphQLFailed, "BAD_USER_INPUT"},
		// Messages that start like auth but aren't.
		{"forbidden character", `{"errors":[{"message":"Forbidden character in name"}]}`, GraphQLFailed, ""},
		{"invalid pagination token", `{"errors":[{"message":"Invalid token for pagination"}]}`, GraphQLFailed, ""},
		{"missing authorization_code", `{"errors":[{"message":"Missing authorization_code"}]}`, GraphQLFailed, ""},
		{"forbidden alone", `{"errors":[{"message":"Forbidden"}]}`, GraphQLAuth, "message"},
		// Any error about auth, among others, with no data.
		{"mixed", `{"errors":[{"message":"x","extensions":{"code":"INPUT_ERROR"}},{"message":"y","extensions":{"code":"UNAUTHENTICATED"}}],"data":null}`, GraphQLAuth, "UNAUTHENTICATED"},
		{"empty data object auth", `{"errors":[{"message":"x","extensions":{"code":"UNAUTHENTICATED"}}],"data":{}}`, GraphQLAuth, "UNAUTHENTICATED"},
		{"empty data object other", `{"errors":[{"message":"x","extensions":{"code":"INPUT_ERROR"}}],"data":{}}`, GraphQLFailed, "INPUT_ERROR"},
		{"partial other", `{"errors":[{"message":"x","path":["b"]}],"data":{"a":1,"b":null}}`, GraphQLPartial, ""},
		// Elements that aren't objects are errors with no code or message.
		{"null and number elements", `{"errors":[null,1,"x"],"data":null}`, GraphQLFailed, ""},
		{"null beside auth", `{"errors":[null,{"extensions":{"code":"UNAUTHENTICATED"}}]}`, GraphQLAuth, "UNAUTHENTICATED"},
		// No errors to classify.
		{"data only", `{"data":{"me":null}}`, "", ""},
		{"empty errors", `{"errors":[],"data":null}`, "", ""},
		{"errors not an array", `{"errors":"bad"}`, "", ""},
		{"array body", `[{"errors":[{"message":"x"}]}]`, "", ""},
		{"not json", `<html>Unauthorized</html>`, "", ""},
		{"cut short", `{"errors":[{"message":"Authentication requ`, "", ""},
		{"empty", ``, "", ""},
		// A number past float64 anywhere changes nothing.
		{"1e999 beside", `{"data":null,"errors":[{"message":"x"}],"extensions":{"cost":1e999}}`, GraphQLFailed, ""},
		{"1e999 in data", `{"data":{"n":1e999},"errors":[{"message":"x"}]}`, GraphQLPartial, ""},
		{"1e999 in data, auth", `{"data":{"n":1e999},"errors":[{"message":"x","extensions":{"code":"UNAUTHENTICATED"}}]}`, GraphQLPartial, "UNAUTHENTICATED"},
		{"1e999 in the error", `{"data":null,"errors":[{"message":"x","extensions":{"code":"UNAUTHENTICATED","cost":1e999}}]}`, GraphQLAuth, "UNAUTHENTICATED"},
		{"status 401.0", `{"data":null,"errors":[{"message":"x","extensions":{"http":{"status":401.0}}}]}`, GraphQLAuth, "status 401"},
	} {
		errs, kind, code := ClassifyGraphQLResponse([]byte(c.body))
		if kind != c.kind || code != c.code {
			t.Errorf("%s: (%q, %q), want (%q, %q)", c.name, kind, code, c.kind, c.code)
		}
		if (errs != nil) != (c.kind != "") {
			t.Errorf("%s: errors %q with kind %q", c.name, errs, kind)
		}
	}
	// The array is the response's own bytes.
	if errs, _, _ := ClassifyGraphQLResponse([]byte(`{"errors": [ {"b":1, "a":12345678901234567890} ]}`)); string(errs) != `[ {"b":1, "a":12345678901234567890} ]` {
		t.Errorf("errors re-encoded: %s", errs)
	}
}
