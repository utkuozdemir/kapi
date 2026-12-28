package mcpserver

import (
	"context"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/utkuozdemir/kapi/api"
)

type createUserInput struct {
	Name     string  `json:"name"               jsonschema:"Display name"`
	ID       *string `json:"id,omitempty"       jsonschema:"User ID in snake_case. Made from the name when omitted"`
	Role     *string `json:"role,omitempty"     jsonschema:"member (default) or admin"`
	Identity *string `json:"identity,omitempty" jsonschema:"The value of the sign-in header which belongs to the user"`
}

type updateUserInput struct {
	User     string  `json:"user"               jsonschema:"User ID"`
	Name     *string `json:"name,omitempty"     jsonschema:"New display name"`
	Role     *string `json:"role,omitempty"     jsonschema:"member or admin"`
	Identity *string `json:"identity,omitempty" jsonschema:"The value of the sign-in header. An empty one removes it"`
}

type createKeyInput struct {
	User string `json:"user" jsonschema:"User ID"`
	Name string `json:"name" jsonschema:"Display name, usually the app or the device, such as laptop"`
}

type upstreamFields struct {
	URL              *string   `json:"url,omitempty"                jsonschema:"Address of the API. /v1 is added when it has no path. Omit it for openrouter, openai, anthropic and google, which have a fixed one"`
	DefaultModelKind *string   `json:"default_model_kind,omitempty" jsonschema:"Kind of the models which report none: chat, embedding, image, audio, rerank or decision"`
	Models           *[]string `json:"models,omitempty"             jsonschema:"Names of the models which kapi offers. * matches any text, and an empty list means all"`
	ShortNames       *bool     `json:"short_names,omitempty"        jsonschema:"Whether clients can leave out the ID of the upstream in model names"`
}

type addUpstreamInput struct {
	upstreamFields

	Name                string  `json:"name"                  jsonschema:"Display name"`
	Type                string  `json:"type"                  jsonschema:"omlx, ollama, vllm, llamacpp, lmstudio, sglang, generic, openrouter, openai, anthropic or google"`
	DefaultMemberAccess string  `json:"default_member_access" jsonschema:"allow or deny: whether members can use the models of this upstream. Ask the user when it is a provider"`
	Pool                *string `json:"pool,omitempty"        jsonschema:"Pool of another upstream, which runs on the same machine. An own pool when omitted"`
	ID                  *string `json:"id,omitempty"          jsonschema:"Upstream ID in snake_case, the first part of its model names. Made from the name when omitted"`
}

type updateUpstreamInput struct {
	upstreamFields

	Upstream            string  `json:"upstream"                        jsonschema:"Upstream ID"`
	Name                *string `json:"name,omitempty"                  jsonschema:"New display name"`
	Type                *string `json:"type,omitempty"                  jsonschema:"Upstream type"`
	DefaultMemberAccess *string `json:"default_member_access,omitempty" jsonschema:"allow or deny"`
	Pool                *string `json:"pool,omitempty"                  jsonschema:"Pool ID. The ID of the upstream itself moves it back to its own pool"`
}

type upstreamIDInput struct {
	Upstream string `json:"upstream" jsonschema:"Upstream ID"`
}

type setPoolInput struct {
	Pool                  string  `json:"pool"                              jsonschema:"Pool ID"`
	Name                  *string `json:"name,omitempty"                    jsonschema:"Display name, by default the one of its upstream"`
	MaxConcurrentRequests *int    `json:"max_concurrent_requests,omitempty" jsonschema:"Max parallel requests, 0 (the default) for no limit"`
	QueueTimeout          *string `json:"queue_timeout,omitempty"           jsonschema:"How long a request may wait, as a Go duration. 0s turns the queue off"`
	TurnDuration          *string `json:"turn_duration,omitempty"           jsonschema:"How long a user keeps their models in memory while others wait, as a Go duration"`
	MemoryBytes           *int64  `json:"memory_bytes,omitempty"            jsonschema:"Memory for models in bytes, 0 (the default) for only what the upstreams report"`
}

type setBudgetInput struct {
	Budget        string `json:"budget"          jsonschema:"Budget ID in snake_case, such as 5h"`
	Window        string `json:"window"          jsonschema:"Rolling window as a Go duration, such as 5h or 168h"`
	MaxActiveTime string `json:"max_active_time" jsonschema:"How long requests of one user can run in the window, as a Go duration"`
	Enforce       bool   `json:"enforce"         jsonschema:"Whether it blocks members who have used it up"`
}

type budgetIDInput struct {
	Budget string `json:"budget" jsonschema:"Budget ID"`
}

type announcementFields struct {
	Title string     `json:"title"           jsonschema:"Title, at most 120 characters"`
	Text  *string    `json:"text,omitempty"  jsonschema:"Markdown with headings, bold, italic, code, links and lists"`
	Until *time.Time `json:"until,omitempty" jsonschema:"When it ends, in RFC 3339. It stays until somebody removes it when omitted"`
}

func (f announcementFields) request() api.AnnouncementRequest {
	return api.AnnouncementRequest{Title: f.Title, Text: f.Text, Until: f.Until}
}

type updateAnnouncementInput struct {
	announcementFields

	Announcement string `json:"announcement" jsonschema:"Announcement ID"`
}

type announcementIDInput struct {
	Announcement string `json:"announcement" jsonschema:"Announcement ID"`
}

type modelDetailsInput struct {
	Model   string           `json:"model"   jsonschema:"Full model name, <upstream>/<model>"`
	Details api.ModelDetails `json:"details" jsonschema:"Replaces all saved details. An empty object removes them"`
}

// addAPITool registers a tool which calls one operation of the Control API.
func addAPITool[In any](
	srv *mcp.Server, name, description string, destructive bool,
	call func(ctx context.Context, in In) (status int, body []byte, err error),
) {
	ann := &mcp.ToolAnnotations{}
	if destructive {
		ann.DestructiveHint = new(true)
	}
	mcp.AddTool(srv, &mcp.Tool{Name: name, Description: description, Annotations: ann},
		func(ctx context.Context, _ *mcp.CallToolRequest, in In) (*mcp.CallToolResult, any, error) {
			status, body, err := call(ctx, in)
			if err != nil {
				return nil, nil, err
			}

			return jsonResult(status, body)
		})
}

// registerAdminTools adds the tools for the objects which kapi manages itself.
func registerAdminTools(srv *mcp.Server, client *api.ClientWithResponses) {
	registerUserTools(srv, client)
	registerUpstreamTools(srv, client)
	registerLimitTools(srv, client)
	registerAnnouncementTools(srv, client)
}

func registerUserTools(srv *mcp.Server, client *api.ClientWithResponses) {
	addAPITool(srv, "create_user", "Add a user. They need an API key or a sign-in identity to send requests.", false,
		func(ctx context.Context, in createUserInput) (int, []byte, error) {
			resp, err := client.CreateUserWithResponse(ctx, api.CreateUserJSONRequestBody{
				Id: normalizeOptionalString(in.ID), Name: in.Name, Role: (*api.Role)(in.Role), Identity: in.Identity,
			})
			if err != nil {
				return 0, nil, err
			}

			return resp.StatusCode(), resp.Body, nil
		})

	addAPITool(srv, "delete_client", "Remove a client which was created in kapi, with its API key.", true,
		func(ctx context.Context, in clientIDInput) (int, []byte, error) {
			resp, err := client.DeleteClientWithResponse(ctx, in.ID)
			if err != nil {
				return 0, nil, err
			}

			return resp.StatusCode(), resp.Body, nil
		})

	addAPITool(srv, "update_user", "Change the name, the role or the sign-in identity of a user.", false,
		func(ctx context.Context, in updateUserInput) (int, []byte, error) {
			resp, err := client.UpdateUserWithResponse(ctx, in.User, api.UpdateUserJSONRequestBody{
				Name: in.Name, Role: (*api.Role)(in.Role), Identity: in.Identity,
			})
			if err != nil {
				return 0, nil, err
			}

			return resp.StatusCode(), resp.Body, nil
		})

	addAPITool(srv, "delete_user", "Remove a user with their API keys and settings, and cancel their requests.", true,
		func(ctx context.Context, in userIDInput) (int, []byte, error) {
			resp, err := client.DeleteUserWithResponse(ctx, in.User)
			if err != nil {
				return 0, nil, err
			}

			return resp.StatusCode(), resp.Body, nil
		})

	addAPITool(
		srv,
		"create_client",
		"Add a client with a new API key to a user. The answer is the only place which shows the key.",
		false,
		func(ctx context.Context, in createKeyInput) (int, []byte, error) {
			resp, err := client.CreateClientWithResponse(ctx, in.User, api.CreateClientJSONRequestBody{Name: in.Name})
			if err != nil {
				return 0, nil, err
			}

			return resp.StatusCode(), resp.Body, nil
		},
	)
}

func registerUpstreamTools(srv *mcp.Server, client *api.ClientWithResponses) {
	// No tool takes the API key of an upstream, because it would then be in the history of a chat.
	addAPITool(
		srv,
		"add_upstream",
		"Add an upstream: an AI server or the API of a provider. If it needs an API key, an admin must enter it in "+
			"the kapi UI under Upstreams. This tool does not accept one, so do not ask the user for it.",
		false,
		func(ctx context.Context, in addUpstreamInput) (int, []byte, error) {
			resp, err := client.CreateUpstreamWithResponse(ctx, api.CreateUpstreamJSONRequestBody{
				Id:                  normalizeOptionalString(in.ID),
				Name:                in.Name,
				Type:                api.UpstreamType(in.Type),
				Url:                 in.URL,
				Pool:                normalizeOptionalString(in.Pool),
				DefaultModelKind:    (*api.ModelKind)(normalizeOptionalString(in.DefaultModelKind)),
				Models:              in.Models,
				DefaultMemberAccess: api.MemberAccess(in.DefaultMemberAccess),
				ShortNames:          in.ShortNames,
			})
			if err != nil {
				return 0, nil, err
			}

			return resp.StatusCode(), resp.Body, nil
		},
	)

	addAPITool(
		srv,
		"update_upstream",
		"Change an upstream. Another address removes its saved API key, and an admin must "+
			"then enter it again in the kapi UI.",
		true,
		func(ctx context.Context, in updateUpstreamInput) (int, []byte, error) {
			resp, err := client.UpdateUpstreamWithResponse(ctx, in.Upstream, api.UpdateUpstreamJSONRequestBody{
				Name:                in.Name,
				Type:                (*api.UpstreamType)(in.Type),
				Url:                 in.URL,
				Pool:                normalizeOptionalString(in.Pool),
				DefaultModelKind:    (*api.ModelKind)(normalizeOptionalString(in.DefaultModelKind)),
				Models:              in.Models,
				DefaultMemberAccess: (*api.MemberAccess)(in.DefaultMemberAccess),
				ShortNames:          in.ShortNames,
			})
			if err != nil {
				return 0, nil, err
			}

			return resp.StatusCode(), resp.Body, nil
		},
	)

	addAPITool(srv, "delete_upstream",
		"Remove an upstream with everything which is saved about its models, and cancel its requests.", true,
		func(ctx context.Context, in upstreamIDInput) (int, []byte, error) {
			resp, err := client.DeleteUpstreamWithResponse(ctx, in.Upstream)
			if err != nil {
				return 0, nil, err
			}

			return resp.StatusCode(), resp.Body, nil
		})
}

func registerLimitTools(srv *mcp.Server, client *api.ClientWithResponses) {
	addAPITool(
		srv,
		"set_pool",
		"Replace all settings of a pool. A missing one gets its default value, so read the current ones with get_config first.",
		false,
		func(ctx context.Context, in setPoolInput) (int, []byte, error) {
			resp, err := client.SetPoolWithResponse(ctx, in.Pool, api.SetPoolJSONRequestBody{
				Name:                  in.Name,
				MaxConcurrentRequests: in.MaxConcurrentRequests,
				QueueTimeout:          in.QueueTimeout,
				TurnDuration:          in.TurnDuration,
				MemoryBytes:           in.MemoryBytes,
			})
			if err != nil {
				return 0, nil, err
			}

			return resp.StatusCode(), resp.Body, nil
		},
	)

	addAPITool(srv, "set_budget", "Add or replace a budget which applies to each user.", false,
		func(ctx context.Context, in setBudgetInput) (int, []byte, error) {
			resp, err := client.SetBudgetWithResponse(ctx, in.Budget, api.SetBudgetJSONRequestBody{
				Window: in.Window, MaxActiveTime: in.MaxActiveTime, Enforce: in.Enforce,
			})
			if err != nil {
				return 0, nil, err
			}

			return resp.StatusCode(), resp.Body, nil
		})

	addAPITool(srv, "delete_budget", "Remove a budget.", true,
		func(ctx context.Context, in budgetIDInput) (int, []byte, error) {
			resp, err := client.DeleteBudgetWithResponse(ctx, in.Budget)
			if err != nil {
				return 0, nil, err
			}

			return resp.StatusCode(), resp.Body, nil
		})

	addAPITool(srv, "set_model_details", "Set the kind, limits, capabilities, tags and scores of a model.", false,
		func(ctx context.Context, in modelDetailsInput) (int, []byte, error) {
			resp, err := client.SetModelDetailsWithResponse(ctx, api.SetModelDetailsJSONRequestBody{
				Model: in.Model, Details: in.Details,
			})
			if err != nil {
				return 0, nil, err
			}

			return resp.StatusCode(), resp.Body, nil
		})
}

func registerAnnouncementTools(srv *mcp.Server, client *api.ClientWithResponses) {
	addAPITool(
		srv,
		"create_announcement",
		"Add an announcement. Every user sees it in the Member Portal, also the names of models which they may not use.",
		false,
		func(ctx context.Context, in announcementFields) (int, []byte, error) {
			resp, err := client.CreateAnnouncementWithResponse(ctx, in.request())
			if err != nil {
				return 0, nil, err
			}

			return resp.StatusCode(), resp.Body, nil
		},
	)

	addAPITool(
		srv,
		"update_announcement",
		"Replace the title, the text and the end of an announcement. get_status has the current ones.",
		false,
		func(ctx context.Context, in updateAnnouncementInput) (int, []byte, error) {
			resp, err := client.UpdateAnnouncementWithResponse(ctx, in.Announcement, in.request())
			if err != nil {
				return 0, nil, err
			}

			return resp.StatusCode(), resp.Body, nil
		},
	)

	addAPITool(srv, "delete_announcement", "Remove an announcement.", true,
		func(ctx context.Context, in announcementIDInput) (int, []byte, error) {
			resp, err := client.DeleteAnnouncementWithResponse(ctx, in.Announcement)
			if err != nil {
				return 0, nil, err
			}

			return resp.StatusCode(), resp.Body, nil
		})
}
