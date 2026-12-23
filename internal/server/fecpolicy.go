package server

import (
	"math"
	"slices"
	"time"

	"github.com/pion/interceptor/pkg/flexfec"
	"github.com/pion/rtp"
)

// standingQueue is more delay than jitter explains: the link is full.
const standingQueue = 25 * time.Millisecond

// linkQuality is what the choice of repair packets depends on.
type linkQuality struct {
	measured   bool    // by transport-cc
	loss       float64 // apart from congestion
	burst      float64 // mean length of a run of losses
	rtt, queue time.Duration
	capBps     int  // what the encoder may send; 0 if unknown
	overuse    bool // seen by the bandwidth estimator
	unstable   bool // congested now or recently

	media, repair float64 // recent bytes
}

func (d *deliveryMonitor) linkQuality() linkQuality {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.expireQueue(time.Now())
	return d.link
}

// budget records the bitrate cap and returns what repair packets leave of it
// for video. At the configured maximum the network isn't known to be the
// limit, so repair comes on top. Small frames may have as much repair as media.
func (d *deliveryMonitor) budget(capBps, limit int, overuse, unstable bool) int {
	d.mu.Lock()
	defer d.mu.Unlock()
	l := &d.link
	l.capBps, l.overuse, l.unstable = capBps, overuse, unstable
	video := capBps
	if capBps < limit && l.repair > 0 {
		video = int(float64(capBps) * max(l.media/(l.media+l.repair), 0.5))
	}
	l.media, l.repair = l.media*0.75, l.repair*0.75
	return max(video, min(capBps, minBitrate))
}

// protect encodes a group's repair packets.
func protect(enc *flexfec.FlexEncoder03, group []rtp.Packet, d *deliveryMonitor, reported float64) (repair []rtp.Packet) {
	media, largest := 0, 0
	for i := range group {
		size := group[i].MarshalSize()
		media, largest = media+size, max(largest, size)
	}
	link := d.linkQuality()
	if !link.measured {
		link.loss = reported
	}
	layout := fecLayout(len(group), largest, link)
	if layout.rows > 0 {
		for row := range slices.Chunk(group, layout.cols) {
			repair = append(repair, enc.EncodeFec(row, 1)...)
		}
	}
	if layout.cols > 0 {
		repair = append(repair, enc.EncodeFec(group, uint32(layout.cols))...)
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	d.link.media += float64(media)
	d.link.repair += float64(len(repair) * largest)
	return repair
}

// repairLayout arranges a group's packets in rows of cols packets. Each
// column gets an XOR packet, which survives a burst of up to cols losses.
// With rows set, each row gets one too. That repairs most frames with several
// scattered losses, which columns alone can't at any sane overhead.
type repairLayout struct{ cols, rows int }

func (l repairLayout) packets() int { return l.cols + l.rows }

// fecLayout decides how repair packets of the given size should protect n
// media packets. Each one costs half the time it occupies the link, and pays
// for itself by making it less likely that the frame, and every later one, has
// to wait for a retransmission. So a nearby viewer on a clean link gets few or
// no repair packets, and a distant or lossy one gets many. Congestion overrides
// that: exactly fecCongested while it lasts, and at least that for a while after.
func fecLayout(n, size int, link linkQuality) (best repairLayout) {
	least, most := 0, max(int(math.Ceil(float64(n)*fecMax)), min(n, fecSmall))
	few := int(math.Ceil(float64(n) * fecCongested))
	if link.unstable {
		// The queue may overflow again, and a retransmission through it takes
		// much longer than the round trip measured without it.
		least = few
	}
	if link.overuse || link.queue > standingQueue {
		least, most = few, few // more would only cause more loss
	}
	// A NACK takes the viewer a few milliseconds on top of the round trip.
	wait := link.rtt + 5*time.Millisecond
	if link.rtt == 0 {
		wait = 50 * time.Millisecond
	}
	const frame = 16 * time.Millisecond
	stall := float64(wait) * (1 + float64(wait)/float64(2*frame)) // summed over the frames held up
	// A stall is worse than the same delay spread evenly, so count the
	// repair packets' own time, with 100 bytes of overhead each, at half.
	cost := float64((size+100)*8) / float64(max(link.capBps, minBitrate)) * float64(time.Second) / 2
	bestCost := math.Inf(1)
	for cols := 0; cols <= most; cols++ {
		for _, l := range []repairLayout{{cols, 0}, {cols, (n + cols - 1) / max(cols, 1)}} {
			if l.packets() < least || l.packets() > most || l.rows > 0 && cols < 2 {
				continue
			}
			if c := float64(l.packets())*cost + unrepaired(n, l, link.loss, link.burst)*stall; c < bestCost {
				best, bestCost = l, c
			}
		}
	}
	return best
}

// unrepaired estimates the chance that a layout can't rebuild n media
// packets. Losses come in runs of the given mean length.
func unrepaired(n int, l repairLayout, loss, burst float64) float64 {
	loss, burst = min(max(loss, 0.001), 0.5), max(burst, 1) // no link is perfect
	starts := loss / burst                                  // chance that a run starts at a given packet
	if l.cols == 0 {
		return 1 - math.Pow(1-starts, float64(n))
	}
	pairs := func(n float64) float64 { return n * (n + 1) / 2 }
	cols, perCol := float64(l.cols), math.Ceil(float64(n)/float64(l.cols))
	// A run longer than a row hits some column twice.
	fail := float64(n) * starts * math.Pow(1-1/burst, cols)
	if l.rows == 0 {
		// Two losses in one column, counting its repair packet.
		fail += cols * pairs(perCol) * loss * starts
	} else {
		// A packet along with both of its repair packets, or four losses on
		// the corners of a rectangle, from separate losses or two runs.
		runs := float64(n) * starts
		fail += float64(n)*math.Pow(loss, 3) + pairs(cols)*pairs(perCol)*math.Pow(loss, 4) +
			runs*runs/2*min(1, (burst-1)/cols)
	}
	return 1 - math.Exp(-fail)
}
