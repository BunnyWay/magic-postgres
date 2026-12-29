package message

// The messages about connections from outside, and their certificate.
var (
	OutsideOpen = add(Message{
		Code: "MP605", Level: Info,
		What: "Computers outside the app can connect, if ALLOWED_IPS has their address.",
		Data: "Each connection needs TLS and the password, also inside the app.",
		Next: "Use the public address of your app, and sslmode=require or a stricter mode.",
	})
	OutsideClosed = add(Message{
		Code: "MP606", Level: Warning,
		What: "There is no usable certificate, so new connections from outside are not possible.",
		Data: "All data is available for the containers in the same app.",
		Next: "Correct the problem above, then start the container again.",
	})
	CertificateKept = add(Message{
		Code: "MP607", Level: Warning,
		What: "The image cannot use the new certificate. The old one stays in use.",
		Data: "This has no effect on the data or on the connections.",
		Next: "Correct the certificate before the old one ends.",
	})
	CertificateNew = add(Message{
		Code: "MP608", Level: Info,
		What: "Postgres uses a new certificate.",
		Data: "The database did not stop, and open connections continue.",
		Next: "If your clients have a copy of the old certificate, replace it.",
	})
	CertificateUnused = add(Message{
		Code: "MP609", Level: Warning,
		What: "The certificate has no effect. The app has no public port 5432, and ALLOWED_IPS has its default.",
		Data: "Only containers in the same app can connect.",
		Next: "To connect from outside, add public port 5432, or set ALLOWED_IPS to a list. If not, remove the certificate.",
	})
	CertificateNotStored = add(Message{
		Code: "MP610", Level: Warning,
		What: "There is a problem with the file of the self-signed certificate on the volume.",
		Data: "Connections work. The certificate can be different after the next start.",
		Next: "Correct the problem above. Then make sure that your clients have the current certificate.",
	})
	CertificateAwaited = add(Message{
		Code: "MP611", Level: Info,
		What: "The image gets a certificate from the authority. Until then, Postgres uses a self-signed one.",
		Data: "Computers in ALLOWED_IPS can connect with sslmode=require.",
		Next: "Wait for MP608 before you use sslmode=verify-full. If there is a problem, the log shows it.",
	})
	CertificateFailed = add(Message{
		Code: "MP612", Level: Warning,
		What: "The authority gave no new certificate that works. The image tries again.",
		Data: "This has no effect on the data or on the access. Postgres keeps its certificate, also after its end.",
		Next: "Correct the problem above. If your web app needs port 80, check your clients before you set TLS_AUTO_CERTIFICATE=off.",
	})
	CertificateNotKept = add(Message{
		Code: "MP613", Level: Warning,
		What: "The image cannot keep the certificate of the authority on the volume.",
		Data: "Connections work. After a restart, Postgres can use a self-signed certificate for some time.",
		Next: "Correct the volume before you start the container again.",
	})
	CertificateImpossible = add(Message{
		Code: "MP614", Level: Warning,
		What: "The image cannot get a certificate from an authority, so it does not ask for one.",
		Data: "This has no effect on the data or on the access. Postgres uses its last certificate, or a self-signed one.",
		Next: "Correct the problem above, then start the container again. Until then, sslmode=verify-full can fail.",
	})
	AutomaticCertificateOff = add(Message{
		Code: "MP615", Level: Info,
		What: "Automatic certificates are off. The image ignores TLS_DOMAIN and ACME_DIRECTORY.",
		Data: "The image leaves port 80 free. External connections still require TLS.",
		Next: "For external connections, check the certificate and client settings in MP605.",
	})
)
