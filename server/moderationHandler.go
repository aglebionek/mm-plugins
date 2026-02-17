package main

import (
	"fmt"
	"time"

	"github.com/mattermost/mattermost/server/public/model"
	"github.com/mattermost/mattermost/server/public/pluginapi"
)

// TODO: This Handler should probably avoid returning model.CommandResponse Instead it would be better to keep output in command file and logic here
type ModerationHandler struct {
	// Mattermost plugin API client
	client *pluginapi.Client

	// Channel ID where reports are sent
	reportChannelId string

	// map of Slow Mode or locked threads.
	// Key - RootID (aka threadID)
	// Value - Unset or 0 = no SlowMode and unlocked. negative duration = locked thread. positive = Slow Mode duration
	SlowModeThreads map[string]time.Duration

	// map of banned users
	// Key = UserID
	// Value = date until ban ends
	BannedUsers map[string]time.Time
}

func NewModerationHandler(client *pluginapi.Client) *ModerationHandler {
	return &ModerationHandler{
		client:          client,
		reportChannelId: "u6shfhe79frzzfqy7wauht81xr",
		SlowModeThreads: make(map[string]time.Duration),
		BannedUsers:     make(map[string]time.Time),
	}
}

func (mh *ModerationHandler) isUserAdmin(userId string, channelId string) (bool, error) {
	channel, err := mh.client.Channel.Get(channelId)

	if err != nil {
		return false, err
	}

	if mh.client.User.HasPermissionToTeam(userId, channel.TeamId, model.PermissionManageTeam) ||
		mh.client.User.HasPermissionTo(userId, model.PermissionManageSystem) {
		return true, nil
	}

	return false, nil
}

// TODO: Consider removing code duplication
func (mh *ModerationHandler) isUserAdminInChannel(userId string, channelId string) (bool, error) {
	channel, err := mh.client.Channel.Get(channelId)

	if err != nil {
		return false, err
	}

	if mh.client.User.HasPermissionToChannel(userId, channelId, model.PermissionManageChannelRoles) ||
		mh.client.User.HasPermissionToTeam(userId, channel.TeamId, model.PermissionManageTeam) ||
		mh.client.User.HasPermissionTo(userId, model.PermissionManageSystem) {
		return true, nil
	}

	return false, nil
}

func (mh *ModerationHandler) lockThread(userId string, channelId string, rootId string, duration time.Duration) *model.CommandResponse {
	isAdmin, err := mh.isUserAdminInChannel(userId, channelId)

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

	if rootId == "" {
		return &model.CommandResponse{
			ResponseType: model.CommandResponseTypeEphemeral,
			Text:         "Must be used from a thread",
		}
	}

	if duration == 0 {
		delete((mh.SlowModeThreads), rootId)
		return &model.CommandResponse{
			ResponseType: model.CommandResponseTypeEphemeral,
			Text:         "Thread unlocked",
		}
	}

	mh.SlowModeThreads[rootId] = duration

	if duration < 0 {
		return &model.CommandResponse{
			ResponseType: model.CommandResponseTypeEphemeral,
			Text:         "Thread locked",
		}
	}

	return &model.CommandResponse{
		ResponseType: model.CommandResponseTypeEphemeral,
		Text:         "Slow Mode enabled",
	}
}

// make the reason optional
func (mh *ModerationHandler) reportThread(postUrl string, teamId string, userId string, reason string) *model.CommandResponse {
	user, err := mh.client.User.Get(userId)
	if err != nil {
		return &model.CommandResponse{
			ResponseType: model.CommandResponseTypeEphemeral,
			Text:         "Failed to fetch user information",
		}
	}
	userName := user.Username
	reportMessage := fmt.Sprintf("Thread reported by @%s: [Link to thread](%s)", userName, postUrl)

	if reason != "" {
		reportMessage += fmt.Sprintf("\nReason: %s", reason)
	}

	// send the message as DM to a specific channel
	channel, err := mh.client.Channel.GetByName(teamId, "moderacja", false)
	if err != nil {
		return &model.CommandResponse{
			ResponseType: model.CommandResponseTypeEphemeral,
			Text:         "Failed to find the moderation channel. Please report this issue to the moderators.",
		}
	}
	channelId := channel.Id

	// send message as system to the channel
	appErr := mh.client.Post.CreatePost(&model.Post{
		ChannelId: channelId,
		Message:   reportMessage,
		Type:      model.PostTypeSystemGeneric,
		UserId:    userId,
	})

	if appErr != nil {
		return &model.CommandResponse{
			ResponseType: model.CommandResponseTypeEphemeral,
			Text:         "Failed to report thread. Please report this issue to the moderators." + appErr.Error(),
		}
	}

	return &model.CommandResponse{
		ResponseType: model.CommandResponseTypeEphemeral,
		Text:         "Thread reported",
	}
}

func (mh *ModerationHandler) timeoutUsers(userIds []string, duration time.Duration) *model.CommandResponse {
	banEnd := time.Now().Unix() + int64(duration.Seconds())

	for _, userId := range userIds {
		mh.BannedUsers[userId] = time.Unix(banEnd, 0)
	}

	return &model.CommandResponse{
		ResponseType: model.CommandResponseTypeEphemeral,
		Text:         "Users timedout",
	}
}

func (mh *ModerationHandler) HandleMessage(post *model.Post) (*model.Post, string) {
	isAdmin, err := mh.isUserAdminInChannel(post.UserId, post.ChannelId)

	// Allow post if user is admin or if something fails
	if err != nil || isAdmin {
		return post, ""
	}

	bannedUntil, found := mh.BannedUsers[post.UserId]
	if found && bannedUntil.After(time.Now()) {
		timeRemaining := time.Until(bannedUntil).Truncate(time.Second)
		mh.client.Post.SendEphemeralPost(post.UserId, &model.Post{
			UserId:    post.UserId,
			ChannelId: post.ChannelId,
			RootId:    post.RootId,
			Message:   fmt.Sprintf("Post blocked because you have been timed out by moderators. Time remaining: %v", timeRemaining),
		})
		return nil, "User timedout by moderators"
	}

	duration, found := (mh.SlowModeThreads)[post.RootId]

	// If the thread is not locked or there is no Slow Mode then just let the message through
	if !found || duration == 0 {
		return post, ""
	}

	// If the thread is locked then block the message
	if duration < 0 {
		mh.client.Post.SendEphemeralPost(post.UserId, &model.Post{
			UserId:    post.UserId,
			ChannelId: post.ChannelId,
			RootId:    post.RootId,
			Message:   "Thread locked by moderators",
		})
		return nil, "Post blocked because the thread is locked"
	}

	// Mattermost uses milliseconds since epoch time
	slowModeCutOff := time.Now().UnixMilli() - int64(duration.Milliseconds())
	postList, err := mh.client.Post.GetPostsSince(post.ChannelId, slowModeCutOff)

	// Fallback to allowing the post if getting post history fails
	if err != nil {
		return post, ""
	}

	for _, foundPost := range postList.Posts {
		if foundPost.UserId == post.UserId && foundPost.RootId == post.RootId && foundPost.CreateAt > slowModeCutOff {
			mh.client.Post.SendEphemeralPost(post.UserId, &model.Post{
				UserId:    post.UserId,
				ChannelId: post.ChannelId,
				RootId:    post.RootId,
				Message:   "Thread is in slow mode, please wait a bit longer before sending another message",
			})
			return nil, "Post blocked by slow mode"
		}
	}

	// Otherwise, allow the post through.
	return post, ""
}
