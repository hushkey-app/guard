package members

import (
	"github.com/hushkey-app/guard/internal/auth"
	"github.com/hushkey-app/guard/internal/telemetry/model"
	"github.com/hushkey-app/guard/server/apis/signin"
	"github.com/hushkey-app/guard/server/apis/store"
	"github.com/mirairoad/howl-go/core/api"
)

// Invite is an address, and whether it is an admin.
//
// The invitation is the row. There is no token in the link somebody is sent,
// because the link is not what lets them in: Google or Apple proves the address
// is theirs and this list says it was invited, so a forwarded link is worth
// nothing to whoever it reaches. Guard sends no email either; the page hands
// over a link and whoever invited them passes it on.
type Invite struct {
	Email string `json:"email"`
	Role  string `json:"role"`
}

func (i Invite) Validate() error {
	return model.Member{Email: i.Email, Role: i.Role}.Validate()
}

// Add invites an address, or changes the role of one already invited.
//
// Inviting somebody who is already there as an admin is a promotion rather than
// an error: "make Ana an admin" and "invite Ana as an admin" are the same
// intention, and making the second fail teaches people to remove somebody
// before they can promote them.
var Add = api.Define(api.Spec[api.None, Invite, model.Member]{
	Name:  "Invite Member",
	Roles: []string{"admin"},
	Handler: func(r *api.Request[api.None, Invite]) (model.Member, error) {
		email := model.NormalizeEmail(r.Body.Email)
		// An address from GUARD_ADMIN_EMAIL is already an admin, by a rule this
		// table cannot express and cannot override. Storing a row for it would
		// only be a row that looks removable and is not.
		if signin.Fixed(email) {
			return model.Member{}, api.BadRequest("that address is named on Settings, Security, so it is let in already and its role is not given here")
		}
		who := ""
		if viewer := auth.Viewer(r.Context()); viewer.SignedIn() {
			who = viewer.Email
			// The same rule as removing yourself: a demotion is a door closing
			// behind the person who pressed it.
			if model.NormalizeEmail(who) == email {
				return model.Member{}, api.BadRequest("you cannot change your own role — ask another admin")
			}
		}
		member, err := store.Get().SaveMember(model.Member{Email: email, Role: r.Body.Role, AddedBy: who})
		if err != nil {
			return model.Member{}, api.BadRequest(err.Error())
		}
		return member, nil
	},
})
