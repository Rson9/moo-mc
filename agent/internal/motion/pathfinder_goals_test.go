package motion

import "testing"

func TestGoalAlgebra(t *testing.T) {
	gxz := NewGoalXZ(100, -50, 2.0)
	if !gxz.IsEnd(BlockPos{X: 101, Y: 12, Z: -49}) {
		t.Fatal("GoalXZ should ignore Y and match within radius 2")
	}
	if gxz.IsEnd(BlockPos{X: 105, Y: 64, Z: -50}) {
		t.Fatal("GoalXZ should reject outside radius")
	}

	gcomp := GoalCompositeAny{Goals: []Goal{
		NewGoalXZ(10, 10, 1.0),
		NewGoalXZ(50, 50, 1.0),
	}}
	if !gcomp.IsEnd(BlockPos{X: 50, Y: 70, Z: 50}) {
		t.Fatal("GoalCompositeAny should match second goal")
	}

	ginv := NewGoalInvert(0, 64, 0, 10.0)
	if ginv.IsEnd(BlockPos{X: 5, Y: 64, Z: 0}) {
		t.Fatal("GoalInvert should not end at distance 5 < 10")
	}
	if !ginv.IsEnd(BlockPos{X: 10, Y: 64, Z: 0}) {
		t.Fatal("GoalInvert should end at distance 10")
	}

	glook := NewGoalLookAtBlock(10, 65, 10, 4.0)
	if !glook.IsEnd(BlockPos{X: 12, Y: 64, Z: 10}) {
		t.Fatal("GoalLookAtBlock should match within 4.0 reach")
	}
	if glook.IsEnd(BlockPos{X: 20, Y: 64, Z: 10}) {
		t.Fatal("GoalLookAtBlock should reject outside reach")
	}
}

func TestAvoidanceCost(t *testing.T) {
	zones := []AvoidanceZone{{X: 10.5, Y: 64, Z: 10.5, Radius: 6.0, RadiusSq: 36.0, Weight: 10.0}}
	near := avoidanceCost(BlockPos{X: 11, Y: 64, Z: 10}, zones)
	far := avoidanceCost(BlockPos{X: 20, Y: 64, Z: 10}, zones)
	if near <= 0 {
		t.Fatalf("expected positive avoidance penalty near mob, got %v", near)
	}
	if far != 0 {
		t.Fatalf("expected 0 avoidance penalty outside radius, got %v", far)
	}
}
