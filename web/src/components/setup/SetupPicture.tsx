/** The three pictures setup shows. Each is decoration: the words beside it say everything. */
type SetupPictureName = 'welcome' | 'empty' | 'done';

export function SetupPicture({ picture }: { picture: SetupPictureName }) {
  return <div className="setup-picture" data-picture={picture} aria-hidden="true" />;
}
