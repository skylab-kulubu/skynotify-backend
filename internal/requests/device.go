package requests

// PutDevice is PUT /v1/me/devices/{id}: the app's installation as it is now.
type PutDevice struct {
	App      string `json:"app" validate:"required,oneof=skyapp" example:"skyapp"`
	Platform string `json:"platform" validate:"required,oneof=ios android" example:"ios"`
	// What token is: a Firebase Installation ID (fid) or an FCM registration token.
	TokenKind string `json:"token_kind" validate:"required,oneof=fid fcm_token" example:"fid"`
	// The installation's push address, 1 to 4096 visible ASCII characters. Never served or logged.
	Token string `json:"token" validate:"required,max=4096,printascii,excludes= " example:"c1x0a2b3c4d5e6f7g8h9i0"`
	// What the person let the phone show.
	OSPermission string `json:"os_permission" validate:"required,oneof=granted provisional denied unknown" example:"granted"`
	// The app's version, at most 64 characters.
	AppVersion string `json:"app_version" validate:"max=64,omitempty,printascii" example:"0.2.0"`
	// The app's language, a BCP 47 tag of at most 35 characters.
	Locale string `json:"locale" validate:"max=35,omitempty,printascii" example:"tr"`
}
