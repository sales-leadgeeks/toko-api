package openapitest

import (
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const doc = `
openapi: 3.1.0
security: [{ bearer: [] }]
paths:
  /things/{id}:
    parameters:
      - { name: id, in: path, required: true, schema: { type: string } }
    get:
      responses:
        '200':
          description: A thing
          content:
            application/json:
              schema:
                type: object
                required: [data]
                properties:
                  data: { $ref: '#/components/schemas/BigThing' }
        '404': { description: Unknown thing }
    put:
      security: []
      requestBody:
        required: true
        content:
          application/json:
            schema: { type: object, required: [name], properties: { name: { type: string } } }
      responses: { '204': { description: Saved } }
    delete:
      responses: { '200': { description: Deleted } }
components:
  securitySchemes:
    bearer: { type: http, scheme: bearer }
  schemas:
    Thing:
      type: object
      required: [id]
      properties:
        id: { type: string, format: uuid }
        note: { type: [string, 'null'] }
        extra: { type: object, additionalProperties: true }
        any: { description: Any value }
    BigThing:
      allOf:
        - $ref: '#/components/schemas/Thing'
        - type: object
          properties: { size: { type: integer } }
    ApiError:
      type: object
      required: [error]
      properties: { error: { type: object, required: [code], properties: { code: { type: string } } } }
`

const id = `"id":"5f0c4a52-7d2b-4c0e-9f43-0d8a4f1f6c11"`

func parse(t *testing.T, doc string) *Spec {
	t.Helper()
	s, err := Parse([]byte(doc))
	require.NoError(t, err)
	return s
}

func TestCheckResponse(t *testing.T) {
	const get, del = "GET /things/{id}", "DELETE /things/{id}"
	for name, tc := range map[string]struct {
		op          string
		status      int
		contentType string
		body        string
		want        string // part of the error; empty: valid
	}{
		"valid":                   {get, 200, "application/json", `{"data":{` + id + `,"note":null,"extra":{"a":1},"any":{"b":2},"size":3}}`, ""},
		"undocumented property":   {get, 200, "application/json", `{"data":{` + id + `,"colour":"red"}}`, "at '/data/colour': not documented"},
		"undocumented at the top": {get, 200, "application/json", `{"data":{` + id + `},"meta":{}}`, "at '/meta': not documented"},
		"missing property":        {get, 200, "application/json", `{"data":{}}`, "missing property 'id'"},
		"wrong type":              {get, 200, "application/json", `{"data":{` + id + `,"size":"3"}}`, "got string, want integer"},
		"wrong format":            {get, 200, "application/json", `{"data":{"id":"7"}}`, "uuid"},
		"null for a list or map":  {get, 200, "application/json", `{"data":null}`, "at '/data'"},
		"no body":                 {get, 200, "", ``, "returned none"},
		"other content type":      {get, 200, "text/plain", `ok`, "not documented"},
		"undocumented status":     {get, 418, "application/json", `{}`, "status 418 is not documented"},
		"error envelope":          {get, 404, "application/json", `{"error":{"code":"NOT_FOUND"}}`, ""},
		"error without envelope":  {get, 404, "text/plain", `gone`, "error body"},
		"body without a schema":   {del, 200, "application/json", `{"ok":true}`, "documented without a body"},
		"empty without a schema":  {del, 200, "", ``, ""},
		"unknown operation":       {"GET /nothing", 200, "", ``, "is not documented"},
	} {
		t.Run(name, func(t *testing.T) {
			err := parse(t, doc).CheckResponse(tc.op, tc.status, http.Header{"Content-Type": {tc.contentType}}, []byte(tc.body))
			if tc.want == "" {
				assert.NoError(t, err)
			} else {
				assert.ErrorContains(t, err, tc.want)
			}
		})
	}
}

func TestCheckRequest(t *testing.T) {
	s := parse(t, doc)
	put := "PUT /things/{id}"
	assert.NoError(t, s.CheckRequest(put, "application/json", []byte(`{"name":"a"}`)))
	assert.ErrorContains(t, s.CheckRequest(put, "application/json", []byte(`{"name":"a","x":1}`)), "at '/x': not documented")
	assert.ErrorContains(t, s.CheckRequest(put, "", nil), "documented as required")
	assert.ErrorContains(t, s.CheckRequest("GET /things/{id}", "application/json", []byte(`{}`)), "request body is not documented")
}

func TestOperations(t *testing.T) {
	s := parse(t, doc)
	assert.Equal(t, []string{"DELETE /things/{id}", "GET /things/{id}", "PUT /things/{id}"}, s.Operations())
	assert.True(t, s.RequiresAuth("GET /things/{id}"), "inherits the document's security")
	assert.False(t, s.RequiresAuth("PUT /things/{id}"), "overrides it")
	assert.Empty(t, s.Lint())
}

func TestLint(t *testing.T) {
	s := parse(t, `
openapi: 3.1.0
paths:
  /a/{id}:
    get:
      security: [{ typo: [] }]
      responses:
        '404': { description: x, content: { application/json: { schema: { $ref: '#/components/schemas/None' } } } }
        '400': { description: x, content: { application/json: {} } }
        '409': { description: x, content: { application/json: { schema: { type: string, nullable: true } } } }
`)
	problems := strings.Join(s.Lint(), "\n")
	for _, want := range []string{
		`path parameter "id" is not declared`, `security scheme "typo" is not declared`, "no 2xx or 3xx response",
		"does not resolve", "has no schema", "`nullable` has no effect",
	} {
		assert.Contains(t, problems, want)
	}
}

func TestParseRejectsOtherVersions(t *testing.T) {
	_, err := Parse([]byte("openapi: 3.0.3\npaths: {}\n"))
	assert.ErrorContains(t, err, "only 3.1")
}
