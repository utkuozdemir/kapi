package admin

import "net/http"

// LocalHandler is Handler for requests of httptest.NewRequest, which have the host name example.com.
func (s *Server) LocalHandler() http.Handler {
	h := s.Handler()

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.Host = "localhost"
		h.ServeHTTP(w, r)
	})
}
