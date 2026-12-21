package vt

import (
	"errors"
	"fmt"
	"math"

	renderer "bnema.dev/vev-vt/core"
	"bnema.dev/vev-vt/graphics"
)

// index moves to the next physical row, scrolling the region when the cursor
// already sits on its last row. It reports whether the row the cursor was on
// survived that scroll by moving up to s.Row-1, which only a deferred wrap
// cares about: a wrap must relink to the row it flowed out of, and
// buffer.scrollUp severs that link on the way. Callers that merely advance,
// such as LF and ESC D, ignore the result.
func (s *Screen) index() (movedUp bool) {
	if s.frame.Height == 0 {
		return false
	}
	if s.Row == s.scrollBottom && s.Row >= s.scrollTop {
		return s.scrollUpRegion(s.scrollTop, s.scrollBottom, 1)
	}
	if s.Row+1 < s.frame.Height {
		s.Row++
		return false
	}
	s.Row = s.frame.Height - 1
	return false
}

func (s *Screen) nextLine() {
	s.buffer.hard(s.Row)
	s.Col = 0
	s.index()
}

func (s *Screen) reverseIndex() {
	if s.frame.Height == 0 {
		return
	}
	if s.Row == s.scrollTop && s.Row <= s.scrollBottom {
		s.scrollDownRegion(s.scrollTop, s.scrollBottom, 1)
		return
	}
	if s.Row > 0 {
		s.Row--
	}
}

// scrollUpBy scrolls the current scroll region up by n lines (CSI S / SU).
// The cursor position is preserved.
func (s *Screen) scrollUpBy(n int) {
	if n <= 0 {
		return
	}
	s.scrollUpRegion(s.scrollTop, s.scrollBottom, n)
}

func (s *Screen) scrollDownBy(n int) {
	if n <= 0 {
		return
	}
	s.scrollDownRegion(s.scrollTop, s.scrollBottom, n)
}

// scrollUpRegion scrolls [top,bottom] up by n. It reports whether any row
// survived by moving up: a region exactly n rows tall is blanked in place, so
// the receiving range [top,bottom-n] is empty and nothing survives. Reporting
// what the scroll observed keeps callers from re-deriving a predicate that this
// function may have declined to act on at all.
func (s *Screen) scrollUpRegion(top, bottom, n int) (shifted bool) {
	if s.frame.Width == 0 || s.frame.Height == 0 || n <= 0 {
		return false
	}
	top, bottom, ok := s.normalizedRegion(top, bottom)
	if !ok {
		return false
	}
	w := s.frame.Width
	height := bottom - top + 1
	graphicsRows := n
	if n > height {
		n = height
	}
	s.scrollGraphicsRegion(top, bottom, -graphicsRows)
	// VT scroll regions always span the full frame width, so we rotate the
	// frame's line offsets (recycling and blanking the evicted rows in place)
	// instead of copying cells. See renderer.Frame.ScrollUp.
	s.emitLineEvicted(top, n)
	s.frame.ScrollUp(top, bottom, n)
	s.buffer.scrollUp(top, bottom, n)
	s.fillMissingRowIDs(s.buffer)
	s.record(renderer.Damage{Kind: renderer.DamageScrollUp, X: 0, Y: top, Width: w, Height: height, Count: n})
	s.record(renderer.Damage{Kind: renderer.DamageText, X: 0, Y: bottom - n + 1, Width: w, Height: n, Count: 1})
	return bottom-n >= top
}

func (s *Screen) emitLineEvicted(top, n int) {
	// Only rows leaving the top edge of the primary screen belong to global
	// scrollback. Interior DECSTBM scroll regions are local mutations.
	if s.alternate != nil || top != 0 {
		return
	}
	// Without a history or an observer nothing consumes the evicted rows, so
	// skip materialising them.
	if s.history == nil && s.OnLineEvicted == nil {
		return
	}
	// Drop scratch sized for a much wider past geometry.
	if cap(s.evictScratch) > 2*s.frame.Width {
		s.evictScratch = nil
	}
	// Read boundaries and IDs before the caller rotates the frame: a soft link
	// belongs to the row it follows, and rotation reassigns row indices.
	for y := top; y < top+n; y++ {
		// The scratch row is only valid for this call: History copies appended
		// rows and OnLineEvicted receives its own copy (see recordEvicted).
		row := s.evictScratch[:0]
		for x := range s.frame.Width {
			row = append(row, s.frame.Cell(x, y))
		}
		s.evictScratch = row
		s.recordEvicted(row, s.buffer.bound(y), s.buffer.rowIDs[y])
		clear(s.evictScratch)
	}
}

func (s *Screen) recordEvicted(row []renderer.Cell, bound LineBound, id RowID) {
	if s.history != nil {
		err := s.history.AppendWithID(row, bound, id)
		if err != nil && !errors.Is(err, ErrHistoryRowTooLarge) {
			panic(err)
		}
		// A nil error records the row; ErrHistoryRowTooLarge explicitly leaves it
		// unrecorded. Both cases continue to the eviction observer below.
	}
	if s.OnLineEvicted != nil {
		s.OnLineEvicted(append([]renderer.Cell(nil), row...))
	}
}

func (s *Screen) scrollDownRegion(top, bottom, n int) {
	if s.frame.Width == 0 || s.frame.Height == 0 || n <= 0 {
		return
	}
	top, bottom, ok := s.normalizedRegion(top, bottom)
	if !ok {
		return
	}
	w := s.frame.Width
	height := bottom - top + 1
	graphicsRows := n
	if n > height {
		n = height
	}
	s.scrollGraphicsRegion(top, bottom, graphicsRows)
	// Full-width region: rotate line offsets instead of copying cells.
	s.frame.ScrollDown(top, bottom, n)
	s.buffer.scrollDown(top, bottom, n)
	s.fillMissingRowIDs(s.buffer)
	s.record(renderer.Damage{Kind: renderer.DamageText, X: 0, Y: top, Width: w, Height: height, Count: 1})
}

func (s *Screen) scrollGraphicsRegion(top, bottom, rows int) {
	if rows == 0 || s.graphics == nil || s.graphics.scene == nil {
		return
	}
	_, cellHeight, ok := s.kittyCellPixels()
	if !ok || cellHeight <= 0 {
		return
	}
	delta := int64(rows) * int64(cellHeight)
	fullScreen := top == 0 && bottom == s.frame.Height-1
	pruneScrollback := fullScreen && rows < 0
	minBottomY := int64(0)
	if pruneScrollback {
		minBottomY = s.graphicsScrollbackFloorY(cellHeight, -rows)
	}
	snapshot := s.graphics.scene.Snapshot()
	placements := snapshot.Placements()
	operations := make([]graphics.Operation, 0, len(placements))
	var pruneIDs []graphics.PlacementID
	for _, placement := range placements {
		destination := placement.Destination()
		if !fullScreen {
			end, valid := destination.Bottom()
			if !valid || destination.Y < 0 || end <= destination.Y {
				continue
			}
			startRow := int(destination.Y / int64(cellHeight))
			endRow := int((end - 1) / int64(cellHeight))
			if startRow < top || endRow > bottom {
				continue
			}
		}
		if delta > 0 && destination.Y > math.MaxInt64-delta || delta < 0 && destination.Y < math.MinInt64-delta {
			continue
		}
		destination.Y += delta
		end, valid := destination.Bottom()
		if !valid {
			continue
		}
		if pruneScrollback && end <= minBottomY {
			pruneIDs = append(pruneIDs, placement.ID())
			continue
		}
		spec := placement.Spec()
		spec.Destination = destination
		operations = append(operations, graphics.Operation{Kind: graphics.OperationUpdatePlacement, PlacementID: placement.ID(), Placement: spec})
	}
	if len(operations) != 0 {
		if err := s.graphics.scene.Apply(operations...); err != nil {
			panic(fmt.Errorf("scroll graphics placements: %w", err))
		}
	}
	if len(pruneIDs) != 0 && s.graphics.kitty != nil {
		s.graphics.kitty.PrunePlacements(pruneIDs)
	}
}

// graphicsScrollbackFloorY returns the lowest pixel Y that can still be reached
// by copy-mode/scrollback after scrolling up by addedRows. Placements whose
// bottom edge falls at or above this floor can no longer be viewed.
func (s *Screen) graphicsScrollbackFloorY(cellHeight, addedRows int) int64 {
	if s.alternate != nil || s.history == nil {
		return 0
	}
	limits := s.history.Limits()
	if limits.MaxRows == 0 && limits.MaxBytes == 0 {
		return 0
	}
	retainedRows := s.history.Len() + addedRows
	if limits.MaxRows > 0 && retainedRows > limits.MaxRows {
		retainedRows = limits.MaxRows
	}
	if retainedRows <= 0 {
		return 0
	}
	if int64(retainedRows) > math.MaxInt64/int64(cellHeight) {
		return math.MinInt64
	}
	return -int64(retainedRows) * int64(cellHeight)
}

func (s *Screen) normalizedRegion(top, bottom int) (int, int, bool) {
	if s.frame.Height == 0 || top > bottom {
		return 0, 0, false
	}
	top = clamp(top, 0, s.frame.Height-1)
	bottom = clamp(bottom, 0, s.frame.Height-1)
	return top, bottom, top <= bottom
}
