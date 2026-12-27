package proto

// MC 26.4.1 ServerboundPlayerActionPacket$Action enum values
// (shifted by +1 from 1.21.4 due to CHANGE_DESTROY_DIRECTION = 1).
const (
	PlayerActionStartDestroyBlock   int32 = 0
	PlayerActionAbortDestroyBlock   int32 = 2
	PlayerActionStopDestroyBlock    int32 = 3
	PlayerActionDropAllItems        int32 = 4
	PlayerActionDropItem            int32 = 5
	PlayerActionReleaseUseItem      int32 = 6
	PlayerActionCancelUseItem       int32 = 7
	PlayerActionSwapItemWithOffhand int32 = 8
)
