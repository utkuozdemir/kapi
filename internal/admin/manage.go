package admin

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"time"

	"github.com/utkuozdemir/kapi/api"
	"github.com/utkuozdemir/kapi/internal/config"
	"github.com/utkuozdemir/kapi/internal/policy"
	"github.com/utkuozdemir/kapi/internal/proxy"
)

// This file has the operations for the objects which kapi manages itself, see ADR 0019.

func (c controlAPI) CreateUser(
	_ context.Context, req api.CreateUserRequestObject,
) (api.CreateUserResponseObject, error) {
	id, err := c.s.engine.AddUser(deref(req.Body.Id), policy.UserEdit{
		Name:     &req.Body.Name,
		Role:     (*config.Role)(req.Body.Role),
		Identity: req.Body.Identity,
	})
	if err != nil {
		return nil, err
	}

	return api.CreateUser201JSONResponse{Id: id}, nil
}

func (c controlAPI) UpdateUser(
	_ context.Context, req api.UpdateUserRequestObject,
) (api.UpdateUserResponseObject, error) {
	err := c.s.engine.UpdateUser(req.User, policy.UserEdit{
		Name:     req.Body.Name,
		Role:     (*config.Role)(req.Body.Role),
		Identity: req.Body.Identity,
	})
	if err != nil {
		return nil, err
	}

	return api.UpdateUser204Response{}, nil
}

func (c controlAPI) DeleteUser(
	_ context.Context, req api.DeleteUserRequestObject,
) (api.DeleteUserResponseObject, error) {
	if err := c.s.engine.DeleteUser(req.User); err != nil {
		return nil, err
	}

	return api.DeleteUser204Response{}, nil
}

func (c controlAPI) CreateClient(
	_ context.Context, req api.CreateClientRequestObject,
) (api.CreateClientResponseObject, error) {
	client, key, err := c.s.engine.CreateAPIKey(req.User, req.Body.Name)
	if err != nil {
		return nil, err
	}

	return api.CreateClient201JSONResponse{
		Id: client.ID, Name: client.Key.Name, Prefix: client.Key.Prefix, Key: key,
	}, nil
}

func (c controlAPI) CreateUpstream(
	_ context.Context, req api.CreateUpstreamRequestObject,
) (api.CreateUpstreamResponseObject, error) {
	in := req.Body
	id, err := c.s.engine.AddUpstream(policy.NewUpstream{
		ID:                  deref(in.Id),
		Name:                in.Name,
		Type:                string(in.Type),
		URL:                 deref(in.Url),
		APIKey:              deref(in.ApiKey),
		Pool:                deref(in.Pool),
		DefaultModelKind:    deref((*string)(in.DefaultModelKind)),
		Models:              list(in.Models),
		DefaultMemberAccess: config.MemberAccess(in.DefaultMemberAccess),
		ShortNames:          in.ShortNames != nil && *in.ShortNames,
	})
	if err != nil {
		return nil, err
	}

	return api.CreateUpstream201JSONResponse{Id: id}, nil
}

func (c controlAPI) UpdateUpstream(
	_ context.Context, req api.UpdateUpstreamRequestObject,
) (api.UpdateUpstreamResponseObject, error) {
	in := req.Body
	err := c.s.engine.UpdateUpstream(req.Upstream, policy.UpstreamEdit{
		Name:                in.Name,
		Type:                (*string)(in.Type),
		URL:                 in.Url,
		APIKey:              in.ApiKey,
		Pool:                in.Pool,
		DefaultModelKind:    (*string)(in.DefaultModelKind),
		Models:              in.Models,
		DefaultMemberAccess: (*config.MemberAccess)(in.DefaultMemberAccess),
		ShortNames:          in.ShortNames,
	})
	if err != nil {
		return nil, err
	}

	return api.UpdateUpstream204Response{}, nil
}

func (c controlAPI) DeleteUpstream(
	_ context.Context, req api.DeleteUpstreamRequestObject,
) (api.DeleteUpstreamResponseObject, error) {
	if err := c.s.engine.DeleteUpstream(req.Upstream); err != nil {
		return nil, err
	}

	return api.DeleteUpstream204Response{}, nil
}

func (c controlAPI) TestUpstream(
	ctx context.Context, req api.TestUpstreamRequestObject,
) (api.TestUpstreamResponseObject, error) {
	uc, err := policy.CheckManagedUpstream("test", config.UpstreamConfig{
		Type: string(req.Body.Type), URL: deref(req.Body.Url), APIKey: strings.TrimSpace(deref(req.Body.ApiKey)),
	})
	if err != nil {
		return nil, badRequest("%s", strings.ReplaceAll(err.Error(), "upstreams.test.", ""))
	}
	if saved, ok := c.s.engine.Config().Upstreams[deref(req.Body.Upstream)]; ok && req.Body.ApiKey == nil &&
		saved.SameAddress(uc) {
		uc.APIKey = saved.APIKey
	}

	check := proxy.CheckUpstream(ctx, uc)

	return api.TestUpstream200JSONResponse{
		Problem:      optional(check.Problem),
		DetectedType: optional(api.UpstreamType(check.Type)),
		Models:       append([]string{}, check.Models...),
	}, nil
}

func (c controlAPI) SetPool(
	_ context.Context, req api.SetPoolRequestObject,
) (api.SetPoolResponseObject, error) {
	pool := config.PoolConfig{
		Name:                  deref(req.Body.Name),
		MaxConcurrentRequests: deref(req.Body.MaxConcurrentRequests),
		Memory:                config.ByteSize(deref(req.Body.MemoryBytes)),
	}
	if req.Body.QueueTimeout != nil {
		queueTimeout, err := time.ParseDuration(*req.Body.QueueTimeout)
		if err != nil {
			return nil, badRequest("queue_timeout must be a duration such as 4m, 0s turns the queue off")
		}
		pool.QueueTimeout = &queueTimeout
	}
	if req.Body.TurnDuration != nil {
		turnDuration, err := parseDuration("turn_duration", req.Body.TurnDuration)
		if err != nil {
			return nil, err
		}
		pool.TurnDuration = &turnDuration
	}
	if err := c.s.engine.SetPool(req.Pool, pool); err != nil {
		return nil, err
	}

	return api.SetPool204Response{}, nil
}

func (c controlAPI) SetBudget(
	_ context.Context, req api.SetBudgetRequestObject,
) (api.SetBudgetResponseObject, error) {
	window, err := parseDuration("window", &req.Body.Window)
	if err != nil {
		return nil, err
	}
	activeTime, err := parseDuration("max_active_time", &req.Body.MaxActiveTime)
	if err != nil {
		return nil, err
	}
	err = c.s.engine.SetBudget(req.Budget, config.BudgetConfig{
		Window: window, MaxActiveTime: activeTime, Enforce: &req.Body.Enforce,
	})
	if err != nil {
		return nil, err
	}

	return api.SetBudget204Response{}, nil
}

func (c controlAPI) DeleteBudget(
	_ context.Context, req api.DeleteBudgetRequestObject,
) (api.DeleteBudgetResponseObject, error) {
	if err := c.s.engine.DeleteBudget(req.Budget); err != nil {
		return nil, err
	}

	return api.DeleteBudget204Response{}, nil
}

func (c controlAPI) CreateAnnouncement(
	_ context.Context, req api.CreateAnnouncementRequestObject,
) (api.CreateAnnouncementResponseObject, error) {
	id, err := c.s.engine.AddAnnouncement(announcementEdit(req.Body))
	if err != nil {
		return nil, err
	}

	return api.CreateAnnouncement201JSONResponse{Id: id}, nil
}

func (c controlAPI) UpdateAnnouncement(
	_ context.Context, req api.UpdateAnnouncementRequestObject,
) (api.UpdateAnnouncementResponseObject, error) {
	if err := c.s.engine.UpdateAnnouncement(req.Announcement, announcementEdit(req.Body)); err != nil {
		return nil, err
	}

	return api.UpdateAnnouncement204Response{}, nil
}

func (c controlAPI) DeleteAnnouncement(
	_ context.Context, req api.DeleteAnnouncementRequestObject,
) (api.DeleteAnnouncementResponseObject, error) {
	if err := c.s.engine.DeleteAnnouncement(req.Announcement); err != nil {
		return nil, err
	}

	return api.DeleteAnnouncement204Response{}, nil
}

func announcementEdit(in *api.AnnouncementRequest) policy.AnnouncementEdit {
	return policy.AnnouncementEdit{Title: in.Title, Text: deref(in.Text), Until: in.Until}
}

func (c controlAPI) SetModelDetails(
	_ context.Context, req api.SetModelDetailsRequestObject,
) (api.SetModelDetailsResponseObject, error) {
	in := req.Body.Details
	mc := config.ModelConfig{
		Kind:            deref((*string)(in.Kind)),
		URL:             strings.TrimSpace(deref(in.Url)),
		Tags:            list(in.Tags),
		ContextWindow:   in.ContextWindow,
		MaxOutputTokens: in.MaxOutputTokens,
	}
	if in.MemoryBytes != nil {
		mc.Memory = config.ByteSize(*in.MemoryBytes)
	}
	if sc := in.Scores; sc != nil {
		mc.Scores = config.ModelScores{
			Overall: sc.Overall, Coding: sc.Coding, General: sc.General,
			Source: strings.TrimSpace(deref(sc.Source)), URL: strings.TrimSpace(deref(sc.Url)),
		}
	}
	if caps := in.Capabilities; caps != nil {
		mc.Capabilities = config.ModelCapabilities{
			Tools: caps.Tools, Reasoning: caps.Reasoning, Vision: caps.Vision,
		}
	}
	if err := c.s.engine.SetModelDetails(req.Body.Model, mc); err != nil {
		return nil, err
	}

	return api.SetModelDetails204Response{}, nil
}

// list returns nil for an empty list, which is how the config has it.
func list(in *[]string) []string {
	if in == nil || len(*in) == 0 {
		return nil
	}

	return *in
}

func configModels(cfg, files *config.Config) []api.ConfigModel {
	out := make([]api.ConfigModel, 0, len(cfg.Models))
	for id, mc := range cfg.Models {
		_, inFiles := files.Models[id]
		details := api.ModelDetails{
			Kind:            optional(api.ModelKind(mc.Kind)),
			Url:             optional(config.RedactURLKeepQuery(mc.URL)),
			Tags:            optionalList(mc.Tags),
			ContextWindow:   mc.ContextWindow,
			MaxOutputTokens: mc.MaxOutputTokens,
			MemoryBytes:     optional(int64(mc.Memory)),
		}
		if mc.Scores != (config.ModelScores{}) {
			details.Scores = &api.ModelScoreValues{
				Overall: mc.Scores.Overall, Coding: mc.Scores.Coding, General: mc.Scores.General,
				Source: optional(mc.Scores.Source), Url: optional(config.RedactURLKeepQuery(mc.Scores.URL)),
			}
		}
		if mc.Capabilities.HasAny() {
			details.Capabilities = &api.ModelCapabilities{
				Tools: mc.Capabilities.Tools, Reasoning: mc.Capabilities.Reasoning, Vision: mc.Capabilities.Vision,
			}
		}
		out = append(out, api.ConfigModel{Id: id, Details: details, Managed: !inFiles})
	}
	slices.SortFunc(out, func(a, b api.ConfigModel) int { return strings.Compare(a.Id, b.Id) })

	return out
}

// requestLog returns a request for the log, without its secrets.
func requestLog(request any) string {
	raw, err := json.Marshal(request)
	if err != nil {
		return ""
	}
	var fields map[string]any
	if err := json.Unmarshal(raw, &fields); err != nil {
		return ""
	}
	if body, ok := fields["Body"].(map[string]any); ok && body["api_key"] != nil {
		body["api_key"] = "REDACTED"
	}
	raw, _ = json.Marshal(fields) //nolint:errchkjson // it was JSON before

	return string(raw)
}
