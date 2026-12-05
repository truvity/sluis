// RegulatedPartyPolicy of the local installation. The kind is planned (ADR 0007, "A regulated party's policy") and the local
// installation has no regulated party, but atoom's state block loads a document of every config kind (ADR 0066), so this one
// forbids everything.
forbid(principal, action, resource);
