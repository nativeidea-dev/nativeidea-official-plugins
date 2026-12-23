package ui

import (
	"fmt"

	"github.com/nativeidea-dev/nativeidea-plugin-sdk/pkg/pluginapi"

	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/database/internal/i18n"
	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/database/internal/model"
)

// EnvTagBadgeID is the toolbar badge identifier used for environment color tags.
const EnvTagBadgeID = "env_tag_badge"

// EnvTagLabel returns the localized display badge for a data source ColorTag.
func EnvTagLabel(colorTag string, msg i18n.Messages) string {
	switch colorTag {
	case model.ColorTagProd:
		return msg.T(i18n.KeyEnvBadgeProd)
	case model.ColorTagStaging:
		return msg.T(i18n.KeyEnvBadgeStaging)
	case model.ColorTagDev:
		return msg.T(i18n.KeyEnvBadgeDev)
	case model.ColorTagLocal:
		return msg.T(i18n.KeyEnvBadgeLocal)
	default:
		return ""
	}
}

// EnvTagTooltip returns a contextual tooltip explaining the environment tag.
func EnvTagTooltip(colorTag string, msg i18n.Messages) string {
	switch colorTag {
	case model.ColorTagProd:
		return msg.T(i18n.KeyEnvTooltipProd)
	case model.ColorTagStaging:
		return msg.T(i18n.KeyColorTagStaging)
	case model.ColorTagDev:
		return msg.T(i18n.KeyColorTagDev)
	case model.ColorTagLocal:
		return msg.T(i18n.KeyColorTagLocal)
	default:
		return ""
	}
}

// EnvTagToolbarBadge constructs a prominent toolbar badge for ColorTag (marked Danger for prod).
func EnvTagToolbarBadge(colorTag string, msg i18n.Messages) (pluginapi.ViewToolbarItem, bool) {
	label := EnvTagLabel(colorTag, msg)
	if label == "" {
		return pluginapi.ViewToolbarItem{}, false
	}
	return pluginapi.ViewToolbarItem{
		ID:      EnvTagBadgeID,
		Kind:    pluginapi.ToolbarItemBadge,
		Label:   label,
		Tooltip: EnvTagTooltip(colorTag, msg),
		Danger:  colorTag == model.ColorTagProd,
	}, true
}

// FormatEnvTagSubtitle formats a Table Editor / Key Inspector tab subtitle with an environment badge prefix.
func FormatEnvTagSubtitle(ds model.DataSourceConfig, msg i18n.Messages) string {
	label := EnvTagLabel(ds.ColorTag, msg)
	if label == "" {
		return ds.Name
	}
	return fmt.Sprintf("[%s] %s", label, ds.Name)
}
