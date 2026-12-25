package settings

// Pair reads the certificate and the key of the customer again. If they are in
// files, the content can be new. A value that is missing or wrong is empty.
func Pair(environ []string) (certificate, key string) {
	v, _, _ := Load(environ)
	return v.Get(TLSCertificate), v.Get(TLSKey)
}
