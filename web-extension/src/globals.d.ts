// OpenCloud installs the design system as a Vue plugin and registers every
// `Oc*` component GLOBALLY (`app.component(c.__name, c)`). An extension runs
// inside that same app, so the components can be used in a template without
// importing them, which is what we want: importing them would bundle a SECOND
// copy into the remote, and that copy would carry its own module state -
// including the icon URL prefix, which is set on the host's copy only, so the
// icons would come out blank.
//
// This reference tells vue-tsc about those global components.
/// <reference types="@opencloud-eu/design-system/types" />

export {}
