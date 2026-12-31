package model

import (
	"errors"
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

func registerQueryHook(t *testing.T, name string, hook func(db *gorm.DB)) {
	t.Helper()
	WaitForChannelReloads()
	require.NoError(t, DB.Callback().Query().After("gorm:query").Register(name, hook))
	t.Cleanup(func() { require.NoError(t, DB.Callback().Query().Remove(name)) })
}

// An enabled channel lists a group with no abilities rows, as after a failed
// abilities write or a direct table edit.
func TestInitChannelCacheRoutesGroupMissingFromAbilities(t *testing.T) {
	resetPricingEndpointTestTables(t)
	require.NoError(t, DB.Create(&Channel{
		Id: 1, Key: "k", Status: common.ChannelStatusEnabled,
		Name: "c1", Group: "default,extra", Models: "m",
	}).Error)
	insertPricingEndpointAbility(t, 1, "m")

	require.NotPanics(t, InitChannelCache)

	assert.True(t, IsChannelEnabledForGroupModel("default", "m", 1))
	assert.True(t, IsChannelEnabledForGroupModel("extra", "m", 1))
}

// Channel 1 is the only channel of group "solo". A regular Channel.Update moves
// it to "default" after the reload read the channels: the cache that the reload
// installs has the move too.
func TestInitChannelCacheGroupMovedBetweenReads(t *testing.T) {
	resetPricingEndpointTestTables(t)
	ch := &Channel{Id: 1, Key: "k", Status: common.ChannelStatusEnabled, Name: "c1", Group: "solo", Models: "m"}
	require.NoError(t, ch.Insert())
	InitChannelCache()
	require.True(t, IsChannelEnabledForGroupModel("solo", "m", 1))

	moved := false
	registerQueryHook(t, "test:move_between_reads", func(db *gorm.DB) {
		if _, ok := db.Statement.Dest.(*[]*Channel); ok && !moved {
			moved = true
			require.NoError(t, (&Channel{Id: 1, Group: "default"}).Update())
		}
	})

	require.NotPanics(t, InitChannelCache)
	require.True(t, moved)
	for range 2 {
		assert.False(t, IsChannelEnabledForGroupModel("solo", "m", 1))
		assert.True(t, IsChannelEnabledForGroupModel("default", "m", 1))
		InitChannelCache()
	}
}

// The routes are made from the channels, so a reload does not need the
// abilities table.
func TestInitChannelCacheRoutesWhenAbilitiesQueryFails(t *testing.T) {
	resetPricingEndpointTestTables(t)
	ch := &Channel{Id: 1, Key: "k", Status: common.ChannelStatusEnabled, Name: "c1", Group: "default", Models: "m"}
	require.NoError(t, ch.Insert())

	WaitForChannelReloads()
	failed := false
	require.NoError(t, DB.Callback().Query().Before("gorm:query").Register("test:fail_abilities", func(db *gorm.DB) {
		if _, ok := db.Statement.Dest.(*[]*Ability); ok {
			failed = true
			_ = db.AddError(errors.New("abilities read failed"))
		}
	}))
	t.Cleanup(func() { require.NoError(t, DB.Callback().Query().Remove("test:fail_abilities")) })

	require.NotPanics(t, InitChannelCache)
	assert.False(t, failed)
	assert.True(t, IsChannelEnabledForGroupModel("default", "m", 1))
}

func TestInitChannelCacheKeepsCacheWhenChannelsQueryFails(t *testing.T) {
	resetPricingEndpointTestTables(t)
	ch := &Channel{Id: 1, Key: "k", Status: common.ChannelStatusEnabled, Name: "c1", Group: "default", Models: "m"}
	require.NoError(t, ch.Insert())
	InitChannelCache()
	require.True(t, IsChannelEnabledForGroupModel("default", "m", 1))

	WaitForChannelReloads()
	failed := false
	require.NoError(t, DB.Callback().Query().Before("gorm:query").Register("test:fail_channels", func(db *gorm.DB) {
		if _, ok := db.Statement.Dest.(*[]*Channel); ok {
			failed = true
			_ = db.AddError(errors.New("channels read failed"))
		}
	}))
	t.Cleanup(func() { require.NoError(t, DB.Callback().Query().Remove("test:fail_channels")) })

	require.NotPanics(t, InitChannelCache)
	require.True(t, failed)
	assert.True(t, IsChannelEnabledForGroupModel("default", "m", 1))
}
