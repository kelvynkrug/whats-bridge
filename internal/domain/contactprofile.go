package domain

// PhotoStatus says why a ContactProfile has a photo or not.
type PhotoStatus string

// Photo statuses.
const (
	PhotoOK PhotoStatus = "ok"
	// PhotoNone is a person or group without a photo.
	PhotoNone PhotoStatus = "none"
	// PhotoHidden is a photo the person does not show to this account.
	PhotoHidden PhotoStatus = "hidden"
	// PhotoFailed is a photo that could not be read or downloaded now.
	PhotoFailed PhotoStatus = "failed"
)

// ContactProfile is what a person or a group shows of itself, for GET /contacts/:jid/profile.
type ContactProfile struct {
	// JID is the canonical chat.
	JID string `json:"jid"`
	// Business is nil when the account is not a business.
	Business    *BusinessProfile `json:"business"`
	PhotoStatus PhotoStatus      `json:"photoStatus"`
	// PhotoPath is the photo on disk, nil unless PhotoStatus is ok.
	PhotoPath *string `json:"photoPath"`
}

// BusinessProfile is what a business filled in on WhatsApp. What it left empty is nil.
type BusinessProfile struct {
	Name       *string         `json:"name"`
	Address    *string         `json:"address"`
	Email      *string         `json:"email"`
	Categories []string        `json:"categories"`
	Timezone   *string         `json:"timezone"`
	Hours      []BusinessHours `json:"hours"`
}

// BusinessHours is when a business opens on a day of the week. Open and Close are HH:MM in
// its timezone, nil when the mode has no hours.
type BusinessHours struct {
	Day   string  `json:"day"`
	Mode  string  `json:"mode"`
	Open  *string `json:"open"`
	Close *string `json:"close"`
}
