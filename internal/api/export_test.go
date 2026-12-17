package api

import "time"

func (s *Server) SetPlaybackTicker(ticker func() (<-chan time.Time, func())) {
	s.playback.mu.Lock()
	defer s.playback.mu.Unlock()
	s.playback.ticker = ticker
}

func (s *Server) SetPlaybackPaths(gitDir, workDir string) {
	s.playback.mu.Lock()
	defer s.playback.mu.Unlock()
	s.playback.gitDir = gitDir
	s.playback.workDir = workDir
}

func PlaybackCapOutput(text string) (string, bool) {
	return playbackCapOutput(text)
}

func (s *Server) SetPlaybackScanTime(d time.Duration) {
	s.playback.mu.Lock()
	defer s.playback.mu.Unlock()
	s.playback.scanBudget = d
}
