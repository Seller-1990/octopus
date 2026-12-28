package op

import (
	"context"
	"errors"

	"github.com/bestruirui/octopus/internal/db"
	"github.com/bestruirui/octopus/internal/model"
	"gorm.io/gorm"
)

func SiteChannelBindingGetByChannelID(channelID int, ctx context.Context) (*model.SiteChannelBinding, error) {
	bindings, err := allSiteChannelBindings(ctx)
	if err != nil {
		return nil, err
	}
	for i := range bindings {
		if bindings[i].ChannelID == channelID {
			binding := bindings[i]
			return &binding, nil
		}
	}
	return nil, gorm.ErrRecordNotFound
}

func SiteChannelBindingMapByChannelIDs(channelIDs []int, ctx context.Context) (map[int]model.SiteChannelBinding, error) {
	result := make(map[int]model.SiteChannelBinding)
	if len(channelIDs) == 0 {
		return result, nil
	}

	bindings, err := allSiteChannelBindings(ctx)
	if err != nil {
		return nil, err
	}
	for _, binding := range bindings {
		result[binding.ChannelID] = binding
	}
	return result, nil
}

// siteBindingsForChannels 从内存绑定缓存（allSiteChannelBindings）取出指定渠道的绑定，
// 只返回命中 channelIDs 的键（同渠道多绑定时与现有遍历保持一致的后写覆盖语义）。
// 调用方在 err == nil 时可确信未出现在 map 中的渠道当前未绑定任何站点，无需再查 SQL。
func siteBindingsForChannels(ctx context.Context, channelIDs []int) (map[int]model.SiteChannelBinding, error) {
	bindings, err := allSiteChannelBindings(ctx)
	if err != nil {
		return nil, err
	}
	wanted := make(map[int]struct{}, len(channelIDs))
	for _, id := range channelIDs {
		wanted[id] = struct{}{}
	}
	out := make(map[int]model.SiteChannelBinding, len(wanted))
	for _, binding := range bindings {
		if _, ok := wanted[binding.ChannelID]; ok {
			out[binding.ChannelID] = binding
		}
	}
	return out, nil
}

// SiteChannelBindingListAll 返回全部站点投影渠道绑定，供 POR 任务按 siteAccountID 分组兄弟渠道。
func SiteChannelBindingListAll(ctx context.Context) ([]model.SiteChannelBinding, error) {
	var bindings []model.SiteChannelBinding
	err := db.GetDB().WithContext(ctx).Find(&bindings).Error
	return bindings, err
}

func ChannelManagedBinding(channelID int, ctx context.Context) (*model.SiteChannelBinding, bool, error) {
	binding, err := SiteChannelBindingGetByChannelID(channelID, ctx)
	if err == nil {
		return binding, true, nil
	}
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, false, nil
	}
	return nil, false, err
}
