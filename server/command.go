package main

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/mattermost/mattermost/server/public/model"
	"github.com/mattermost/mattermost/server/public/pluginapi"
)

type Handler struct {
	client            *pluginapi.Client
	moderationHandler *ModerationHandler
}

type Command interface {
	Handle(args *model.CommandArgs) (*model.CommandResponse, error)
	executeLockThreadCommand(args *model.CommandArgs) *model.CommandResponse
	executeAmIAdminCommand(args *model.CommandArgs) *model.CommandResponse
	executeTimeoutCommand(args *model.CommandArgs) *model.CommandResponse
	executeReportThreadCommand(args *model.CommandArgs) *model.CommandResponse
}

const amIAdminCommandTrigger = "am_i_admin"
const reportThreadCommandTrigger = "report_thread"
const slowModeCommandTrigger = "slow_mode"
const timeoutCommandTrigger = "timeout"

// Register all your slash commands in the NewCommandHandler function.
func NewCommandHandler(client *pluginapi.Client, moderationHandler *ModerationHandler) Command {
	err := client.SlashCommand.Register(&model.Command{
		Trigger:          amIAdminCommandTrigger,
		AutoComplete:     true,
		AutoCompleteDesc: "Lets you know if you are an admin in current channel",
	})
	if err != nil {
		client.Log.Error("Failed to register command", "error", err)
	}

	err = client.SlashCommand.Register(&model.Command{
		Trigger:          reportThreadCommandTrigger,
		AutoComplete:     true,
		AutoCompleteDesc: "Report this thread to moderators",
		AutoCompleteHint: "[reason (optional)]",
		AutocompleteData: model.NewAutocompleteData(reportThreadCommandTrigger, "[reason]",
			"Reason for reporting the thread (optional)"),
	})
	if err != nil {
		client.Log.Error("Failed to register command", "error", err)
	}

	err = client.SlashCommand.Register(&model.Command{
		Trigger:          slowModeCommandTrigger,
		AutoComplete:     true,
		AutoCompleteDesc: "Toggle slow mode or lock the thread",
		AutoCompleteHint: "[duration]",
		AutocompleteData: model.NewAutocompleteData(timeoutCommandTrigger, "[duration]",
			"Negative value to lock, 0 to unlock, positive to set Slow Mode (ex. \"5m\" for 5 minutes)"),
	})
	if err != nil {
		client.Log.Error("Failed to register command", "error", err)
	}

	err = client.SlashCommand.Register(&model.Command{
		Trigger:          timeoutCommandTrigger,
		AutoComplete:     true,
		AutoCompleteDesc: "Timeout users for a specific duration",
		AutoCompleteHint: "[duration] [@username]",
		AutocompleteData: model.NewAutocompleteData(timeoutCommandTrigger, "[duration] [@username]", "Duration of timeout and user mentions"),
	})
	if err != nil {
		client.Log.Error("Failed to register command", "error", err)
	}

	return &Handler{
		client:            client,
		moderationHandler: moderationHandler,
	}
}

// ExecuteCommand hook calls this method to execute the commands that were registered in the NewCommandHandler function.
func (c *Handler) Handle(args *model.CommandArgs) (*model.CommandResponse, error) {
	trigger := strings.TrimPrefix(strings.Fields(args.Command)[0], "/")
	switch trigger {
	case amIAdminCommandTrigger:
		return c.executeAmIAdminCommand(args), nil
	case reportThreadCommandTrigger:
		return c.executeReportThreadCommand(args), nil
	case slowModeCommandTrigger:
		return c.executeLockThreadCommand(args), nil
	case timeoutCommandTrigger:
		return c.executeTimeoutCommand(args), nil
	default:
		return &model.CommandResponse{
			ResponseType: model.CommandResponseTypeEphemeral,
			Text:         fmt.Sprintf("Unknown command: %s", args.Command),
		}, nil
	}
}

func (c *Handler) executeLockThreadCommand(args *model.CommandArgs) *model.CommandResponse {
	if len(strings.Fields(args.Command)) < 2 {
		return &model.CommandResponse{
			ResponseType: model.CommandResponseTypeEphemeral,
			Text:         "Missing duration (must include time unit, ex. \"-1m\" or \"1h\")",
		}
	}

	duration, err := time.ParseDuration(strings.Fields(args.Command)[1])

	if err != nil {
		return &model.CommandResponse{
			ResponseType: model.CommandResponseTypeEphemeral,
			Text:         "Could not parse duration (must include time unit, ex. \"-1m\" or \"1h\")",
		}
	}

	return c.moderationHandler.lockThread(args.UserId, args.ChannelId, args.RootId, duration)
}

func (c *Handler) executeReportThreadCommand(args *model.CommandArgs) *model.CommandResponse {
	reason := ""
	if len(strings.Fields(args.Command)) > 1 {
		reason = strings.Join(strings.Fields(args.Command)[1:], " ")
	}

	rootId := args.RootId
	if rootId == "" {
		return &model.CommandResponse{
			ResponseType: model.CommandResponseTypeEphemeral,
			Text:         "Must be used from a thread",
		}
	}

	post, err := c.moderationHandler.client.Post.GetPost(rootId)
	if err != nil {
		return &model.CommandResponse{
			ResponseType: model.CommandResponseTypeEphemeral,
			Text:         "Could not fetch thread information",
		}
	}

	team, err := c.moderationHandler.client.Team.GetByName("local")
	if err != nil {
		return &model.CommandResponse{
			ResponseType: model.CommandResponseTypeEphemeral,
			Text:         "Could not fetch team information",
		}
	}

	postUrl := "http://localhost:8065/local/pl/" + post.Id
	return c.moderationHandler.reportThread(postUrl, team.Id, args.UserId, reason)
}

func (c *Handler) executeAmIAdminCommand(args *model.CommandArgs) *model.CommandResponse {
	isAdmin, err := c.moderationHandler.isUserAdminInChannel(args.UserId, args.ChannelId)

	if err != nil {
		return &model.CommandResponse{
			ResponseType: model.CommandResponseTypeEphemeral,
			Text:         "Failed to fetch information",
		}
	}

	isAdminString := "Admin"
	if !isAdmin {
		isAdminString = "Not admin"
	}

	return &model.CommandResponse{
		ResponseType: model.CommandResponseTypeEphemeral,
		Text:         isAdminString,
	}
}

func (c *Handler) executeTimeoutCommand(args *model.CommandArgs) *model.CommandResponse {
	isAdmin, err := c.moderationHandler.isUserAdmin(args.UserId, args.ChannelId)

	if err != nil {
		return &model.CommandResponse{
			ResponseType: model.CommandResponseTypeEphemeral,
			Text:         "Could not check permissions",
		}
	}

	if !isAdmin {
		return &model.CommandResponse{
			ResponseType: model.CommandResponseTypeEphemeral,
			Text:         "Insufficient permissions",
		}
	}

	users := slices.Collect(maps.Values(args.UserMentions))

	if len(strings.Fields(args.Command)) < 3 {
		return &model.CommandResponse{
			ResponseType: model.CommandResponseTypeEphemeral,
			Text:         "Please specify duration and list of user mentions",
		}
	}

	duration, err := time.ParseDuration(strings.Fields(args.Command)[1])

	if err != nil {
		return &model.CommandResponse{
			ResponseType: model.CommandResponseTypeEphemeral,
			Text:         "Could not parse duration (ex. 30m, 1h)",
		}
	}

	if len(users) < 1 {
		return &model.CommandResponse{
			ResponseType: model.CommandResponseTypeEphemeral,
			Text:         "Must @ at least one user",
		}
	}

	return c.moderationHandler.timeoutUsers(users, duration)
}
