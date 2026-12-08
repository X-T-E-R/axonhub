package objects

type ProjectProfiles struct {
	ActiveProfile string           `json:"activeProfile"`
	Profiles      []ProjectProfile `json:"profiles"`
}

type ProjectProfile struct {
	Name string `json:"name"`
	// Nil preserves legacy configuration; a non-nil empty list denies every model.
	ModelIDs             *[]string            `json:"modelIDs,omitempty"`
	ChannelIDs           []int                `json:"channelIDs,omitempty"`
	ChannelTags          []string             `json:"channelTags,omitempty"`
	ChannelTagsMatchMode ChannelTagsMatchMode `json:"channelTagsMatchMode,omitempty"`
	ModelQuotas          []APIKeyModelQuota   `json:"modelQuotas,omitempty"`
}

func (p *ProjectProfile) MatchChannelTags(tags []string) bool {
	if p == nil || len(p.ChannelTags) == 0 {
		return true
	}

	return MatchChannelTags(p.ChannelTags, p.ChannelTagsMatchMode, tags)
}

func (p *ProjectProfile) Clone() *ProjectProfile {
	if p == nil {
		return nil
	}
	cp := *p
	if p.ModelIDs != nil {
		ids := make([]string, len(*p.ModelIDs))
		copy(ids, *p.ModelIDs)
		cp.ModelIDs = &ids
	}
	if len(p.ChannelIDs) > 0 {
		cp.ChannelIDs = make([]int, len(p.ChannelIDs))
		copy(cp.ChannelIDs, p.ChannelIDs)
	}
	if len(p.ChannelTags) > 0 {
		cp.ChannelTags = make([]string, len(p.ChannelTags))
		copy(cp.ChannelTags, p.ChannelTags)
	}
	cp.ModelQuotas = cloneModelQuotas(p.ModelQuotas)
	return &cp
}

func (p *ProjectProfiles) Clone() *ProjectProfiles {
	if p == nil {
		return nil
	}
	out := &ProjectProfiles{
		ActiveProfile: p.ActiveProfile,
		Profiles:      make([]ProjectProfile, len(p.Profiles)),
	}
	for i := range p.Profiles {
		out.Profiles[i] = *p.Profiles[i].Clone()
	}
	return out
}
