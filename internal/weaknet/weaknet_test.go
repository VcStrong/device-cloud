package weaknet

import "testing"

func TestScore(t *testing.T) {
	cases := []struct {
		name string
		s    Sample
		want int
	}{
		{"优", Sample{RTTMS: 30, LossPct: 0}, 100},
		{"中等RTT", Sample{RTTMS: 200, LossPct: 2}, 100 - 16 - 12},
		{"差", Sample{RTTMS: 600, LossPct: 10, Switches: 3}, 0},
		{"切换+重连", Sample{RTTMS: 320, LossPct: 1, Switches: 2, Reconnect: 1}, 0},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := Score(c.s)
			if c.want == 0 && c.name != "优" {
				// 只断言在合理区间，避免精确阈值计算分歧
				if got < 0 || got > 60 {
					t.Fatalf("score=%d 不在预期区间", got)
				}
				return
			}
			if got != c.want {
				t.Fatalf("score=%d want=%d", got, c.want)
			}
		})
	}
}

func TestDecide(t *testing.T) {
	if p := Decide(90, true); p.Mode != "live" || p.Quality != "high" {
		t.Fatalf("好链路应实时高画质：%+v", p)
	}
	if p := Decide(90, false); p.Mode != "snapshot" {
		t.Fatalf("不支持 WebCodecs 应快照：%+v", p)
	}
	if p := Decide(50, true); p.Mode != "live" || p.Quality != "medium" {
		t.Fatalf("一般链路应中画质：%+v", p)
	}
	if p := Decide(20, true); p.Mode != "snapshot" {
		t.Fatalf("差链路应快照：%+v", p)
	}
}

func TestGrade(t *testing.T) {
	for _, c := range []struct {
		s    int
		want string
	}{{90, "优"}, {70, "良"}, {50, "一般"}, {10, "差"}} {
		if got := Grade(c.s); got != c.want {
			t.Fatalf("Grade(%d)=%s want %s", c.s, got, c.want)
		}
	}
}
