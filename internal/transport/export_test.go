package transport

// Done is closed once no more frames are queued, however many are unread.
func (s *Stream) Done() <-chan struct{} { return s.done }
